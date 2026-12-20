package coordinator

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
)

type fakeModelLister struct {
	id        string
	installed bool
	mu        sync.Mutex
	list      func(ctx context.Context) ([]string, error)
	calls     atomic.Int32
}

func (f *fakeModelLister) ID() string   { return f.id }
func (f *fakeModelLister) Pool() string { return "codex-sub" }
func (f *fakeModelLister) Health(context.Context) adapter.HealthStatus {
	return adapter.HealthStatus{AgentID: f.id, Pool: "codex-sub", Installed: f.installed, Binary: "fake"}
}
func (f *fakeModelLister) Run(context.Context, adapter.RunRequest, func(adapter.StreamEvent)) (*adapter.RunResult, error) {
	return &adapter.RunResult{}, nil
}
func (f *fakeModelLister) ListModels(ctx context.Context) ([]string, error) {
	f.calls.Add(1)
	f.mu.Lock()
	fn := f.list
	f.mu.Unlock()
	if fn == nil {
		return nil, nil
	}
	return fn(ctx)
}

func (f *fakeModelLister) setList(fn func(ctx context.Context) ([]string, error)) {
	f.mu.Lock()
	f.list = fn
	f.mu.Unlock()
}

func fleetAgent(t *testing.T, c *Coordinator, agentID string) adapter.HealthStatus {
	t.Helper()
	fleet, err := c.Fleet(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range fleet.Agents {
		if agent.AgentID == agentID {
			return agent
		}
	}
	t.Fatalf("agent %q missing from fleet", agentID)
	return adapter.HealthStatus{}
}

func TestMergeModelChoicesOrderAndDedupe(t *testing.T) {
	got := mergeModelChoices(
		[]string{" configured ", "", "shared", "configured"},
		[]string{"discovered-a", "shared", " discovered-b ", ""},
	)
	want := []string{"configured", "shared", "discovered-a", "discovered-b"}
	if !slices.Equal(got, want) {
		t.Fatalf("mergeModelChoices = %v, want %v", got, want)
	}
	if got := mergeModelChoices([]string{}, []string{"live"}); !slices.Equal(got, []string{"live"}) {
		t.Fatalf("empty configured list must keep discovered models, got %v", got)
	}
	if got := mergeModelChoices(nil, nil); len(got) != 0 {
		t.Fatalf("empty merge = %v, want empty", got)
	}
}

func TestFleetDiscoversModelsAsyncAndCachesWithinTTL(t *testing.T) {
	coord, _, _ := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), func(cfg *config.Config) {
		agent := cfg.Agents["codex"]
		agent.ModelChoices = []string{" configured ", "", "shared"}
		cfg.Agents["codex"] = agent
	})
	coord.modelDiscoveryTTL = 150 * time.Millisecond

	started := make(chan struct{}, 1)
	lister := &fakeModelLister{id: "codex", installed: true}
	lister.setList(func(ctx context.Context) ([]string, error) {
		started <- struct{}{}
		return []string{"live-a", "shared", " live-b ", ""}, nil
	})
	coord.RegisterAdapter(lister)

	// The first response returns configured choices immediately while the
	// listing command runs in the background.
	status := fleetAgent(t, coord, "codex")
	if !slices.Equal(status.ModelChoices, []string{"configured", "shared"}) {
		t.Fatalf("first Fleet model choices = %v", status.ModelChoices)
	}
	<-started
	waitFor(t, func() bool {
		got := fleetAgent(t, coord, "codex").ModelChoices
		return slices.Equal(got, []string{"configured", "shared", "live-a", "live-b"})
	})
	if calls := lister.calls.Load(); calls != 1 {
		t.Fatalf("listing calls = %d, want 1", calls)
	}
	// A second request inside the TTL uses the cache without another call.
	got := fleetAgent(t, coord, "codex").ModelChoices
	if !slices.Equal(got, []string{"configured", "shared", "live-a", "live-b"}) {
		t.Fatalf("cached model choices = %v", got)
	}
	if calls := lister.calls.Load(); calls != 1 {
		t.Fatalf("listing calls inside TTL = %d, want 1", calls)
	}
}

func TestModelDiscoveryRefreshesAfterTTLAndKeepsLastGoodOnFailure(t *testing.T) {
	coord, _, _ := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), func(cfg *config.Config) {
		agent := cfg.Agents["codex"]
		agent.ModelChoices = nil
		cfg.Agents["codex"] = agent
	})
	coord.modelDiscoveryTTL = 60 * time.Millisecond
	calls := make(chan int, 4)
	var callNum atomic.Int32
	lister := &fakeModelLister{id: "codex", installed: true}
	lister.setList(func(context.Context) ([]string, error) {
		n := int(callNum.Add(1))
		calls <- n
		if n == 1 {
			return []string{"live-a"}, nil
		}
		return nil, errors.New("listing failed")
	})
	coord.RegisterAdapter(lister)

	fleetAgent(t, coord, "codex")
	if n := <-calls; n != 1 {
		t.Fatalf("first call number = %d", n)
	}
	waitFor(t, func() bool {
		return slices.Equal(fleetAgent(t, coord, "codex").ModelChoices, []string{"live-a"})
	})
	waitFor(t, func() bool {
		coord.modelDiscoveryMu.Lock()
		defer coord.modelDiscoveryMu.Unlock()
		entry := coord.modelDiscovery["codex"]
		return entry != nil && !entry.refreshing
	})

	time.Sleep(2 * coord.modelDiscoveryTTL)
	start := time.Now()
	status := fleetAgent(t, coord, "codex")
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("Fleet blocked for %v during refresh", elapsed)
	}
	if !slices.Equal(status.ModelChoices, []string{"live-a"}) {
		t.Fatalf("stale cache should keep last good models, got %v", status.ModelChoices)
	}
	if n := <-calls; n != 2 {
		t.Fatalf("second call number = %d", n)
	}
	waitFor(t, func() bool {
		coord.modelDiscoveryMu.Lock()
		defer coord.modelDiscoveryMu.Unlock()
		entry := coord.modelDiscovery["codex"]
		return entry != nil && !entry.refreshing
	})
	// Failure leaves the last good list in place.
	if got := fleetAgent(t, coord, "codex").ModelChoices; !slices.Equal(got, []string{"live-a"}) {
		t.Fatalf("failed refresh cleared models: %v", got)
	}

	lister.setList(func(context.Context) ([]string, error) {
		n := int(callNum.Add(1))
		calls <- n
		return []string{"live-b", "live-c"}, nil
	})
	time.Sleep(2 * coord.modelDiscoveryTTL)
	fleetAgent(t, coord, "codex")
	if n := <-calls; n != 3 {
		t.Fatalf("third call number = %d", n)
	}
	waitFor(t, func() bool {
		return slices.Equal(fleetAgent(t, coord, "codex").ModelChoices, []string{"live-b", "live-c"})
	})
}

func TestFleetSkipsDiscoveryWhenDisabledOrUninstalled(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		coord, _, _ := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), func(cfg *config.Config) {
			agent := cfg.Agents["codex"]
			agent.ModelChoices = []string{"configured"}
			agent.DisableModelDiscovery = true
			cfg.Agents["codex"] = agent
		})
		lister := &fakeModelLister{id: "codex", installed: true}
		lister.setList(func(context.Context) ([]string, error) { return []string{"live"}, nil })
		coord.RegisterAdapter(lister)
		got := fleetAgent(t, coord, "codex").ModelChoices
		if !slices.Equal(got, []string{"configured"}) {
			t.Fatalf("disabled discovery choices = %v", got)
		}
		time.Sleep(20 * time.Millisecond)
		if calls := lister.calls.Load(); calls != 0 {
			t.Fatalf("disabled discovery made %d calls", calls)
		}
	})

	t.Run("uninstalled", func(t *testing.T) {
		coord, _, _ := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), func(cfg *config.Config) {
			agent := cfg.Agents["codex"]
			agent.ModelChoices = []string{"configured"}
			cfg.Agents["codex"] = agent
		})
		lister := &fakeModelLister{id: "codex", installed: false}
		lister.setList(func(context.Context) ([]string, error) { return []string{"live"}, nil })
		coord.RegisterAdapter(lister)
		got := fleetAgent(t, coord, "codex").ModelChoices
		if !slices.Equal(got, []string{"configured"}) {
			t.Fatalf("uninstalled discovery choices = %v", got)
		}
		time.Sleep(20 * time.Millisecond)
		if calls := lister.calls.Load(); calls != 0 {
			t.Fatalf("uninstalled discovery made %d calls", calls)
		}
	})
}

func TestFleetDoesNotBlockOnSlowLister(t *testing.T) {
	coord, _, _ := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), func(cfg *config.Config) {
		agent := cfg.Agents["codex"]
		agent.ModelChoices = []string{"configured"}
		cfg.Agents["codex"] = agent
	})
	started := make(chan struct{})
	release := make(chan struct{})
	lister := &fakeModelLister{id: "codex", installed: true}
	lister.setList(func(ctx context.Context) ([]string, error) {
		close(started)
		select {
		case <-release:
			return []string{"slow-model"}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	coord.RegisterAdapter(lister)
	t.Cleanup(func() {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = coord.Shutdown(cancelCtx)
	})

	start := time.Now()
	status := fleetAgent(t, coord, "codex")
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("Fleet blocked for %v on slow lister", elapsed)
	}
	if !slices.Equal(status.ModelChoices, []string{"configured"}) {
		t.Fatalf("first slow-lister choices = %v", status.ModelChoices)
	}
	<-started
	start = time.Now()
	if got := fleetAgent(t, coord, "codex").ModelChoices; !slices.Equal(got, []string{"configured"}) {
		t.Fatalf("in-flight slow-lister choices = %v", got)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("Fleet blocked for %v while refresh in flight", elapsed)
	}
	close(release)
	waitFor(t, func() bool {
		return slices.Equal(fleetAgent(t, coord, "codex").ModelChoices, []string{"configured", "slow-model"})
	})
}

func TestWarmModelDiscoveryFillsCacheBeforeFirstFleet(t *testing.T) {
	coord, _, _ := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), func(cfg *config.Config) {
		agent := cfg.Agents["codex"]
		agent.ModelChoices = []string{"configured"}
		cfg.Agents["codex"] = agent
	})
	lister := &fakeModelLister{id: "codex", installed: true}
	lister.setList(func(context.Context) ([]string, error) {
		return []string{"live-a"}, nil
	})
	coord.RegisterAdapter(lister)

	coord.WarmModelDiscovery(context.Background())
	waitFor(t, func() bool { return lister.calls.Load() == 1 })
	waitFor(t, func() bool {
		coord.modelDiscoveryMu.Lock()
		defer coord.modelDiscoveryMu.Unlock()
		entry := coord.modelDiscovery["codex"]
		return entry != nil && !entry.refreshing
	})

	got := fleetAgent(t, coord, "codex").ModelChoices
	if !slices.Equal(got, []string{"configured", "live-a"}) {
		t.Fatalf("first Fleet after warm-up = %v, want configured then discovered", got)
	}
	if calls := lister.calls.Load(); calls != 1 {
		t.Fatalf("listing calls = %d, want 1 (Fleet should use the warm cache)", calls)
	}
}

func TestWarmModelDiscoverySkipsDisabledAgents(t *testing.T) {
	coord, _, _ := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), func(cfg *config.Config) {
		agent := cfg.Agents["codex"]
		agent.DisableModelDiscovery = true
		cfg.Agents["codex"] = agent
	})
	lister := &fakeModelLister{id: "codex", installed: true}
	lister.setList(func(context.Context) ([]string, error) { return []string{"live-a"}, nil })
	coord.RegisterAdapter(lister)

	coord.WarmModelDiscovery(context.Background())
	time.Sleep(50 * time.Millisecond)
	if calls := lister.calls.Load(); calls != 0 {
		t.Fatalf("listing calls = %d, want 0 when discovery is disabled", calls)
	}
}
