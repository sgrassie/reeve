package coordinator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/store"
)

const localWorkerModel = "local/qwen"

// fakeLlama is a minimal llama-server: /health, /slots, /props and chat.
type fakeLlama struct {
	*httptest.Server
	healthy  atomic.Bool
	busy     atomic.Bool
	chats    atomic.Int64
	chatWait time.Duration
}

func newFakeLlama(t *testing.T) *fakeLlama {
	t.Helper()
	f := &fakeLlama{}
	f.healthy.Store(true)
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if !f.healthy.Load() {
			http.Error(w, "loading", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/slots", func(w http.ResponseWriter, _ *http.Request) {
		if !f.healthy.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 0, "is_processing": f.busy.Load(), "n_ctx": 50176}})
	})
	mux.HandleFunc("/props", func(w http.ResponseWriter, _ *http.Request) {
		if !f.healthy.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_slots": 1})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		f.chats.Add(1)
		select {
		case <-time.After(f.chatWait):
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "local answer"}}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5},
		})
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

// withLocalWorker declares models.local-llama as a worker driven by the
// "codex" mock with the model string localWorkerModel.
func withLocalWorker(baseURL string) func(*config.Config) {
	return func(cfg *config.Config) {
		m := cfg.Models["local-llama"]
		if baseURL != "" {
			m.BaseURL = baseURL + "/v1"
		}
		m.WorkerAgent, m.WorkerModel = "codex", localWorkerModel
		cfg.Models["local-llama"] = m
	}
}

func orchScope(proj *store.Project, sess *store.Session) mcpserver.RunScope {
	return mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator}
}

func delegateAsync(t *testing.T, coord *Coordinator, proj *store.Project, sess *store.Session, model, wsName string) string {
	t.Helper()
	res, err := coord.Delegate(context.Background(), orchScope(proj, sess),
		mcpserver.DelegateInput{Agent: "codex", Model: model, Prompt: "work", WorkspaceName: wsName, Async: true})
	if err != nil {
		t.Fatal(err)
	}
	return res.(map[string]any)["run_id"].(string)
}

func runStatus(t *testing.T, coord *Coordinator, runID string) string {
	t.Helper()
	run, err := coord.Store().GetRun(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	return run.Status
}

func sawQueued(t *testing.T, coord *Coordinator, runID string) bool {
	t.Helper()
	evs, err := coord.Store().ListRunEvents(context.Background(), runID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Kind == "status" && strings.Contains(ev.PayloadJSON, `"status":"queued"`) {
			return true
		}
	}
	return false
}

func TestLocalWorkerUsageBookedToLocalPool(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), withLocalWorker(""))
	for _, tt := range []struct{ model, ws string }{{localWorkerModel, "a"}, {"gpt-paid", "b"}} {
		if _, err := coord.Delegate(ctx, orchScope(proj, sess),
			mcpserver.DelegateInput{Agent: "codex", Model: tt.model, Prompt: "work", WorkspaceName: tt.ws}); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().Add(-time.Minute)
	local, err := coord.Store().SumUsageSince(ctx, "local-llama", since)
	if err != nil {
		t.Fatal(err)
	}
	paid, err := coord.Store().SumUsageSince(ctx, "codex-sub", since)
	if err != nil {
		t.Fatal(err)
	}
	// The mock reports 100 input and 50 output tokens per run.
	if local.InputTokens != 100 || paid.InputTokens != 100 {
		t.Fatalf("local=%+v paid=%+v, want one run's usage in each pool", local, paid)
	}
}

func TestLocalWorkersRunOneAtATime(t *testing.T) {
	var active, peak atomic.Int64
	gate := make(chan struct{})
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, _ adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		n := active.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		select {
		case <-gate:
		case <-ctx.Done():
		}
		active.Add(-1)
		return &adapter.RunResult{FinalOutput: "ok"}, nil
	})
	coord, proj, sess := newTestCoordinatorWith(t, 4, worker, withLocalWorker(""))
	ids := []string{
		delegateAsync(t, coord, proj, sess, localWorkerModel, "a"),
		delegateAsync(t, coord, proj, sess, localWorkerModel, "b"),
		delegateAsync(t, coord, proj, sess, localWorkerModel, "c"),
	}
	waitFor(t, func() bool {
		queued := 0
		for _, id := range ids {
			if sawQueued(t, coord, id) {
				queued++
			}
		}
		return active.Load() == 1 && queued == 2
	})
	close(gate)
	waitFor(t, func() bool {
		for _, id := range ids {
			if runStatus(t, coord, id) != store.RunCompleted {
				return false
			}
		}
		return true
	})
	if peak.Load() != 1 {
		t.Fatalf("peak concurrent local runs = %d, want 1", peak.Load())
	}
}

func TestQueuedLocalRunsDoNotHoldGlobalSlots(t *testing.T) {
	gate := make(chan struct{})
	var paidStarted atomic.Bool
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		if req.Model != localWorkerModel {
			paidStarted.Store(true)
			return &adapter.RunResult{FinalOutput: "paid"}, nil
		}
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return &adapter.RunResult{FinalOutput: "local"}, nil
	})
	coord, proj, sess := newTestCoordinatorWith(t, 2, worker, withLocalWorker(""))
	defer close(gate)
	local := []string{
		delegateAsync(t, coord, proj, sess, localWorkerModel, "a"),
		delegateAsync(t, coord, proj, sess, localWorkerModel, "b"),
		delegateAsync(t, coord, proj, sess, localWorkerModel, "c"),
	}
	waitFor(t, func() bool {
		return sawQueued(t, coord, local[1]) || sawQueued(t, coord, local[0]) || sawQueued(t, coord, local[2])
	})
	paid := delegateAsync(t, coord, proj, sess, "gpt-paid", "d")
	waitFor(t, func() bool { return runStatus(t, coord, paid) == store.RunCompleted })
	if !paidStarted.Load() {
		t.Fatal("paid run did not start while local runs were queued")
	}
}

func TestCancelQueuedLocalRun(t *testing.T) {
	ctx := context.Background()
	gate := make(chan struct{})
	var starts atomic.Int64
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, _ adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		starts.Add(1)
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return &adapter.RunResult{FinalOutput: "ok"}, nil
	})
	coord, proj, sess := newTestCoordinatorWith(t, 4, worker, withLocalWorker(""))
	first := delegateAsync(t, coord, proj, sess, localWorkerModel, "a")
	waitFor(t, func() bool { return starts.Load() == 1 })
	queued := delegateAsync(t, coord, proj, sess, localWorkerModel, "b")
	waitFor(t, func() bool { return sawQueued(t, coord, queued) })

	if err := coord.CancelRun(ctx, queued); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return runStatus(t, coord, queued) == store.RunCancelled })
	ws, err := coord.Store().GetWorkspaceByName(ctx, proj.ID, "b")
	if err != nil {
		t.Fatal(err)
	}
	if ws.LockRunID != "" {
		t.Fatalf("cancelled queued run still holds the workspace lock: %q", ws.LockRunID)
	}
	if starts.Load() != 1 {
		t.Fatalf("cancelled queued run reached the adapter")
	}
	close(gate)
	waitFor(t, func() bool { return runStatus(t, coord, first) == store.RunCompleted })
	third := delegateAsync(t, coord, proj, sess, localWorkerModel, "c")
	waitFor(t, func() bool { return runStatus(t, coord, third) == store.RunCompleted })
}

func TestLocalWorkerModelCompleteDoesNotDeadlock(t *testing.T) {
	llama := newFakeLlama(t)
	var coord *Coordinator
	var mu sync.Mutex
	var content string
	var callErr error
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		run, err := coord.Store().GetRun(ctx, req.RunID)
		if err != nil {
			return nil, err
		}
		res, err := coord.CompleteModel(ctx, mcpserver.RunScope{SessionID: run.SessionID, RunID: run.ID, WorkspaceID: run.WorkspaceID, Role: store.RoleWorker},
			models.CompleteRequest{ModelAlias: "local-llama", Prompt: "summarise"})
		mu.Lock()
		callErr = err
		if res != nil {
			content = res.Content
		}
		mu.Unlock()
		return &adapter.RunResult{FinalOutput: "ok"}, nil
	})
	c, proj, sess := newTestCoordinatorWith(t, 2, worker, withLocalWorker(llama.URL))
	coord = c
	id := delegateAsync(t, coord, proj, sess, localWorkerModel, "a")
	waitFor(t, func() bool { return runStatus(t, coord, id) == store.RunCompleted })
	mu.Lock()
	defer mu.Unlock()
	if callErr != nil || content != "local answer" {
		t.Fatalf("model_complete inside a local worker: content=%q err=%v", content, callErr)
	}
}

func TestHandoffFromLocalToPaidMarksEscalated(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), withLocalWorker(""))
	escalated := func(runID string) bool {
		t.Helper()
		outcomes, err := coord.Store().RecentRoutingOutcomes(ctx, proj.ID, time.Now().Add(-time.Hour), 50)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, o := range outcomes {
			if o.Escalated {
				n++
			}
		}
		_ = runID
		return n > 0
	}
	delegate := func(model, ws string) {
		t.Helper()
		if _, err := coord.Delegate(ctx, orchScope(proj, sess), mcpserver.DelegateInput{Agent: "codex", Model: model, Prompt: "implement it", WorkspaceName: ws}); err != nil {
			t.Fatal(err)
		}
	}
	handoff := func(ws, model string) {
		t.Helper()
		if _, err := coord.Handoff(ctx, orchScope(proj, sess), mcpserver.HandoffInput{WorkspaceName: ws, ToAgent: "codex", Model: model, Instruction: "finish it"}); err != nil {
			t.Fatal(err)
		}
	}
	delegate("gpt-paid", "paid")
	handoff("paid", "gpt-other")
	delegate(localWorkerModel, "stay")
	handoff("stay", localWorkerModel)
	if escalated("") {
		t.Fatal("paid-to-paid or local-to-local handoff was counted as an escalation")
	}
	delegate(localWorkerModel, "esc")
	handoff("esc", "gpt-paid")
	if !escalated("") {
		t.Fatal("local-to-paid handoff was not recorded as an escalation")
	}
}

func escalatedPrompts(t *testing.T, coord *Coordinator, projectID string) []string {
	t.Helper()
	outcomes, err := coord.Store().RecentRoutingOutcomes(context.Background(), projectID, time.Now().Add(-time.Hour), 50)
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	for _, o := range outcomes {
		if o.Escalated {
			prompts = append(prompts, o.Prompt)
		}
	}
	slices.Sort(prompts)
	return prompts
}

// The brief tells the orchestrator to send one correction before handing off.
// The correction is a new run, but one failed task must count once, under the
// kind of the task that was delegated: only the first run of the series is
// marked.
func TestHandoffAfterCorrectionMarksOriginalLocalRun(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), withLocalWorker(""))
	scope := orchScope(proj, sess)
	if _, err := coord.Delegate(ctx, scope, mcpserver.DelegateInput{Agent: "codex", Model: "gpt-paid", Prompt: "Earlier paid work", WorkspaceName: "w"}); err != nil {
		t.Fatal(err)
	}
	res, err := coord.Delegate(ctx, scope, mcpserver.DelegateInput{Agent: "codex", Model: localWorkerModel, Prompt: "Implement the parser", WorkspaceMode: "reuse_worktree", WorkspaceName: "w"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.MessageWorker(ctx, scope, res.(map[string]any)["run_id"].(string), "The test still fails"); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.Handoff(ctx, scope, mcpserver.HandoffInput{WorkspaceName: "w", ToAgent: "codex", Model: "gpt-paid", Instruction: "finish it"}); err != nil {
		t.Fatal(err)
	}
	if got, want := escalatedPrompts(t, coord, proj.ID), []string{"Implement the parser"}; !slices.Equal(got, want) {
		t.Fatalf("escalated runs = %v, want %v (not the correction, not the earlier paid run)", got, want)
	}
}
