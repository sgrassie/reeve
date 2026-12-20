package coordinator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

// captureOrchestrator records each orchestrator request the mock receives.
func captureOrchestrator(t *testing.T, c *Coordinator) func() []adapter.RunRequest {
	t.Helper()
	ad, err := c.getAdapter("claude")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var reqs []adapter.RunRequest
	ad.(*adapter.MockAdapter).SetHandler(func(_ context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		mu.Lock()
		reqs = append(reqs, req)
		mu.Unlock()
		return &adapter.RunResult{ExternalID: "ext-" + req.RunID, FinalOutput: "Done: " + req.Prompt}, nil
	})
	return func() []adapter.RunRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]adapter.RunRequest(nil), reqs...)
	}
}

func TestProjectSessionIsCreatedOnceOnTheProjectDefault(t *testing.T) {
	ctx := context.Background()
	c, proj, _ := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	first, err := c.ProjectSession(ctx, proj.ID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.ProjectSession(ctx, proj.ID)
	if err != nil || again.ID != first.ID || first.Kind != store.SessionKindProject {
		t.Fatalf("project session = %+v then %+v, %v", first, again, err)
	}
	if first.OrchestratorAgent != proj.DefaultOrchestrator {
		t.Fatalf("orchestrator = %q, want the project default %q", first.OrchestratorAgent, proj.DefaultOrchestrator)
	}
	if _, err := c.ProjectSession(ctx, "proj_missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown project: err = %v", err)
	}
}

func TestSessionTurnsAndDecisionsQueueReportsForTheCoordinator(t *testing.T) {
	ctx := context.Background()
	c, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	requests := captureOrchestrator(t, c)
	chat, err := c.ProjectSession(ctx, proj.ID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.SendPrompt(ctx, sess.ID, "fix the login redirect"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AskUser(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator},
		mcpserver.AskUserInput{Question: "Which database?", Options: []mcpserver.AskUserOption{{Label: "SQLite"}, {Label: "Postgres"}}}); err != nil {
		t.Fatal(err)
	}
	pending, _ := c.store.ListReports(ctx, store.ReportFilter{ProjectID: proj.ID, Undelivered: true})
	if len(pending) != 2 || pending[0].Kind != store.ReportTurnFinished || !strings.Contains(pending[0].Summary, "fix the login redirect") ||
		pending[1].Kind != store.ReportDecisionOpened || !strings.Contains(pending[1].Summary, "Which database?") {
		t.Fatalf("reports = %+v", pending)
	}
	n := len(requests())

	// The coordinator's own turn reads them, files no report about itself,
	// and marks them delivered.
	if _, err := c.SendPrompt(ctx, chat.ID, "what's going on?"); err != nil {
		t.Fatal(err)
	}
	req := requests()[n]
	for _, want := range []string{"project coordinator", "project_start_session", "## Sessions", sess.Title, "## Session updates", "Which database?"} {
		if !strings.Contains(req.SystemAppend, want) {
			t.Errorf("coordinator brief lacks %q:\n%s", want, req.SystemAppend)
		}
	}
	if !req.ProjectCoordinator {
		t.Error("coordinator run was not flagged as the project coordinator")
	}
	if pending, _ := c.store.ListReports(ctx, store.ReportFilter{ProjectID: proj.ID, Undelivered: true}); len(pending) != 0 {
		t.Fatalf("reports not delivered: %+v", pending)
	}
	if all, _ := c.store.ListReports(ctx, store.ReportFilter{ProjectID: proj.ID}); len(all) != 2 {
		t.Fatalf("the coordinator reported on itself: %+v", all)
	}

	// The next coordinator turn does not repeat them.
	if _, err := c.SendPrompt(ctx, chat.ID, "and now?"); err != nil {
		t.Fatal(err)
	}
	if last := requests()[len(requests())-1]; strings.Contains(last.SystemAppend, "## Session updates") {
		t.Fatalf("delivered updates repeated:\n%s", last.SystemAppend)
	}
}

func TestCoordinatorToolsStartReadAndMessageSessions(t *testing.T) {
	ctx := context.Background()
	c, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	captureOrchestrator(t, c)
	chat, _ := c.ProjectSession(ctx, proj.ID)
	scope := mcpserver.RunScope{ProjectID: proj.ID, SessionID: chat.ID, Role: store.RoleOrchestrator, ProjectCoordinator: true}

	started, err := c.StartProjectSession(ctx, scope, mcpserver.StartSessionInput{Title: "Upgrade Go", Prompt: "bump go to 1.27"})
	if err != nil {
		t.Fatal(err)
	}
	if started.Session.Title != "Upgrade Go" || started.RunID == "" || started.Session.Kind != "" {
		t.Fatalf("started = %+v", started)
	}
	waitFor(t, func() bool {
		s, _ := c.store.GetSession(ctx, started.Session.ID)
		return s.Status == store.SessionIdle
	})

	list, err := c.ProjectSessions(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range list {
		ids = append(ids, s.ID)
	}
	if len(list) != 2 || !strings.Contains(strings.Join(ids, ","), sess.ID) || strings.Contains(strings.Join(ids, ","), chat.ID) {
		t.Fatalf("listed %v, want both work sessions and not the chat", ids)
	}

	read, err := c.ReadSession(ctx, scope, started.Session.ID)
	if err != nil || len(read.RecentTurns) != 1 || !strings.Contains(read.RecentTurns[0].Output, "bump go") {
		t.Fatalf("read = %+v, %v", read, err)
	}

	if _, err := c.MessageSession(ctx, scope, started.Session.ID, "also update the CI image"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		r, _ := c.ReadSession(ctx, scope, started.Session.ID)
		return len(r.RecentTurns) == 2
	})

	// Only sessions in the coordinator's own project, and never itself.
	otherScope := scope
	otherScope.ProjectID = "proj_other"
	if _, err := c.ReadSession(ctx, otherScope, sess.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-project read: err = %v", err)
	}
	if _, err := c.MessageSession(ctx, scope, chat.ID, "hi me"); err == nil {
		t.Fatal("coordinator messaged itself")
	}
}
