package coordinator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

func askInput() mcpserver.AskUserInput {
	return mcpserver.AskUserInput{
		Question: "Which database?",
		Options: []mcpserver.AskUserOption{
			{Label: "SQLite", Consequence: "Keep one binary."},
			{Label: "Postgres", Consequence: "Needs a server."},
		},
		Recommended: 0,
		Reversible:  true,
	}
}

// orchestratorPrompts records each orchestrator prompt and can hold a turn open.
type orchestratorPrompts struct {
	mu      sync.Mutex
	prompts []string
	hold    chan struct{}
}

func (o *orchestratorPrompts) handler(ctx context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
	o.mu.Lock()
	o.prompts = append(o.prompts, req.Prompt)
	hold := o.hold
	o.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
		}
	}
	return &adapter.RunResult{FinalOutput: "ok"}, nil
}

func (o *orchestratorPrompts) list() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.prompts...)
}

func orchestratorMock(t *testing.T, coord *Coordinator) *orchestratorPrompts {
	t.Helper()
	rec := &orchestratorPrompts{}
	coord.adapters["claude"].(*adapter.MockAdapter).SetHandler(rec.handler)
	return rec
}

func TestAskUserOpensADecisionAndFlagsTheSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	coord, proj, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	subID, ch := coord.bus.Subscribe(64)
	defer coord.bus.Unsubscribe(subID)
	coord.StartAttentionWatcher(ctx, 10*time.Millisecond, time.Hour)

	scope := mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, RunID: "run_1", AgentID: "codex", Role: store.RoleWorker}
	d, err := coord.AskUser(ctx, scope, askInput())
	if err != nil {
		t.Fatal(err)
	}
	if d.SessionID != sess.ID || d.ProjectID != proj.ID || d.RunID != "run_1" || d.AgentID != "codex" || d.Role != store.RoleWorker || d.Status != store.DecisionOpen {
		t.Fatalf("decision = %+v", d)
	}
	waitForAttention(t, ch, func(s attention.Snapshot) bool {
		return s.Sessions[sess.ID].State == attention.StateWaitingOnYou
	})

	bad := askInput()
	bad.Options = bad.Options[:1]
	if _, err := coord.AskUser(ctx, scope, bad); err == nil {
		t.Fatal("one option should be refused")
	}
}

func TestAnsweringAnIdleSessionStartsATurnWithTheAnswer(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	rec := orchestratorMock(t, coord)
	d, err := coord.AskUser(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator}, askInput())
	if err != nil {
		t.Fatal(err)
	}

	answered, err := coord.AnswerDecision(ctx, d.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if answered.Chosen == nil || *answered.Chosen != 1 {
		t.Fatalf("answered = %+v", answered)
	}
	waitFor(t, func() bool { return len(rec.list()) == 1 })
	prompt := rec.list()[0]
	for _, want := range []string{d.ID, "Which database?", "Postgres"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("answer prompt %q lacks %q", prompt, want)
		}
	}
	waitFor(t, func() bool {
		got, _ := coord.store.GetDecision(ctx, d.ID)
		return got.DeliveredAt != nil
	})
}

func TestAnswerForABusySessionArrivesWhenTheTurnEnds(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	rec := orchestratorMock(t, coord)
	rec.hold = make(chan struct{})

	if _, err := coord.StartPrompt(ctx, sess.ID, "Build it"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(rec.list()) == 1 })
	d, err := coord.AskUser(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator}, askInput())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.AnswerDecision(ctx, d.ID, 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := coord.store.GetDecision(ctx, d.ID); got.DeliveredAt != nil {
		t.Fatal("answer marked delivered while the session was busy")
	}

	rec.mu.Lock()
	close(rec.hold)
	rec.hold = nil
	rec.mu.Unlock()
	waitFor(t, func() bool { return len(rec.list()) == 2 })
	if p := rec.list()[1]; !strings.Contains(p, "SQLite") {
		t.Fatalf("follow-up prompt = %q", p)
	}
}

func TestAnswerErrors(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	orchestratorMock(t, coord)
	if _, err := coord.AnswerDecision(ctx, "dec_missing", 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing err = %v", err)
	}
	d, _ := coord.AskUser(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator}, askInput())
	if _, err := coord.AnswerDecision(ctx, d.ID, 5); err == nil {
		t.Fatal("out-of-range option accepted")
	}
	if _, err := coord.AnswerDecision(ctx, d.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.AnswerDecision(ctx, d.ID, 1); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("second answer err = %v", err)
	}
}
