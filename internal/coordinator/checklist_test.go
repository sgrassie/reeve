package coordinator

import (
	"context"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

func TestUpdateChecklistStoresAndAnnounces(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	subID, ch := coord.bus.Subscribe(16)
	defer coord.bus.Unsubscribe(subID)

	scope := mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, RunID: "run_o", AgentID: "claude", Role: store.RoleOrchestrator}
	c, err := coord.UpdateChecklist(ctx, scope, mcpserver.ChecklistInput{
		Title: " Fix login ",
		Steps: []store.ChecklistStep{{Text: " Reproduce ", Status: store.StepDone}, {Text: "Fix", Status: store.StepActive}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.SessionID != sess.ID || c.RunID != "run_o" || c.AgentID != "claude" || c.Title != "Fix login" || c.Steps[0].Text != "Reproduce" {
		t.Fatalf("checklist = %+v", c)
	}
	stored, err := coord.Checklist(ctx, sess.ID)
	if err != nil || stored == nil || stored.Title != "Fix login" {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	for env := range ch {
		if env.Type == "checklist.updated" {
			if env.SessionID != sess.ID {
				t.Fatalf("event session = %q", env.SessionID)
			}
			break
		}
	}

	if _, err := coord.UpdateChecklist(ctx, scope, mcpserver.ChecklistInput{}); err == nil {
		t.Fatal("empty checklist accepted")
	}

	_, other, err := coord.CreateSession(ctx, proj.RootPath, "other", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := coord.Checklist(ctx, other.ID); err != nil || got != nil {
		t.Fatalf("session without a checklist = %+v, %v", got, err)
	}
}
