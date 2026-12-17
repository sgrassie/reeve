package coordinator

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stuart/mousagetes/internal/adapter"
	"github.com/stuart/mousagetes/internal/config"
	"github.com/stuart/mousagetes/internal/events"
	"github.com/stuart/mousagetes/internal/gitwt"
	"github.com/stuart/mousagetes/internal/mcpserver"
	"github.com/stuart/mousagetes/internal/models"
	"github.com/stuart/mousagetes/internal/quota"
	"github.com/stuart/mousagetes/internal/store"
)

func newTestCoordinator(t *testing.T, maxRuns int, worker *adapter.MockAdapter) (*Coordinator, *store.Project, *store.Session) {
	t.Helper()
	ctx := context.Background()
	repo := initRepo(t)
	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	cfg.Daemon.MaxConcurrentRuns = maxRuns
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	coord := New(cfg, st, gitwt.NewManager(st, cfg.Daemon.WorktreeRoot), events.NewBus(st), qe, models.NewClient(cfg, qe),
		map[string]adapter.AgentAdapter{
			"claude": adapter.NewMock("claude", "claude-sub", nil),
			"codex":  worker,
		})
	proj, sess, err := coord.CreateSession(ctx, repo, "t", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	return coord, proj, sess
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for condition")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestCancelRunWaitsForExitBeforeReleasingLock checks that the workspace lock is
// held until the adapter has returned, and that a run which finishes during the
// termination grace window stays cancelled.
func TestCancelRunWaitsForExitBeforeReleasingLock(t *testing.T) {
	ctx := context.Background()
	started := make(chan struct{})
	var exited atomic.Bool
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		close(started)
		<-ctx.Done()
		// Simulate a slow SIGTERM grace period, then a clean exit.
		time.Sleep(100 * time.Millisecond)
		exited.Store(true)
		return &adapter.RunResult{FinalOutput: "finished anyway"}, nil
	})
	coord, proj, sess := newTestCoordinator(t, 2, worker)

	res, err := coord.Delegate(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator},
		mcpserver.DelegateInput{Agent: "codex", Prompt: "work", WorkspaceName: "feat", Async: true})
	if err != nil {
		t.Fatal(err)
	}
	runID := res.(map[string]any)["run_id"].(string)
	<-started

	if err := coord.CancelRun(ctx, runID); err != nil {
		t.Fatalf("CancelRun: %v", err)
	}
	if !exited.Load() {
		t.Fatal("CancelRun returned before the agent exited")
	}
	run, err := coord.Store().GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunCancelled {
		t.Fatalf("expected cancelled status to stick, got %s", run.Status)
	}
	waitFor(t, func() bool {
		ws, err := coord.Store().GetWorkspace(ctx, run.WorkspaceID)
		return err == nil && ws.LockRunID == ""
	})
}

func TestWorkerRunsRespectConcurrencyCap(t *testing.T) {
	ctx := context.Background()
	var running, peak atomic.Int32
	release := make(chan struct{})
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		running.Add(-1)
		return &adapter.RunResult{FinalOutput: "ok"}, nil
	})
	coord, proj, sess := newTestCoordinator(t, 2, worker)

	var runIDs []string
	for i := 0; i < 4; i++ {
		res, err := coord.Delegate(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator},
			mcpserver.DelegateInput{Agent: "codex", Prompt: "read", WorkspaceMode: "read_only", Async: true})
		if err != nil {
			t.Fatal(err)
		}
		runIDs = append(runIDs, res.(map[string]any)["run_id"].(string))
	}
	waitFor(t, func() bool { return running.Load() == 2 })
	time.Sleep(50 * time.Millisecond)
	if peak.Load() > 2 {
		t.Fatalf("expected at most 2 concurrent worker runs, saw %d", peak.Load())
	}
	close(release)
	waitFor(t, func() bool {
		for _, id := range runIDs {
			r, err := coord.Store().GetRun(ctx, id)
			if err != nil || r.Status != store.RunCompleted {
				return false
			}
		}
		return true
	})
	if peak.Load() > 2 {
		t.Fatalf("expected at most 2 concurrent worker runs, saw %d", peak.Load())
	}
}
