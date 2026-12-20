package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/store"
)

func TestTUIShowsOpenDecisionsAndAnswersThem(t *testing.T) {
	m, st := setupTestTUI(t)
	defer m.cancel()
	ctx := context.Background()
	d, err := st.CreateDecision(ctx, &store.Decision{
		ProjectID: m.project.ID, SessionID: m.session.ID, Role: store.RoleOrchestrator, Question: "Which database?",
		Options:     []store.DecisionOption{{Label: "SQLite", Consequence: "One binary."}, {Label: "Postgres"}},
		Recommended: 0, Reversible: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	m = runCmd(t, m, m.fetchStateCmd())
	view := m.View()
	for _, want := range []string{"Which database?", "1. SQLite (recommended)", "One binary.", "2. Postgres", "/decide"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view lacks %q:\n%s", want, view)
		}
	}
	// A second refresh does not repeat the card.
	m = runCmd(t, m, m.fetchStateCmd())
	if n := strings.Count(m.View(), "Which database?"); n != 1 {
		t.Fatalf("card shown %d times", n)
	}

	u, _ := m.executeSlashCommand("/decide 3")
	m = u.(Model)
	if !strings.Contains(m.View(), "Usage: /decide") {
		t.Fatalf("out-of-range option not refused:\n%s", m.View())
	}

	u, cmd := m.executeSlashCommand("/decide 2")
	m = runCmd(t, u.(Model), cmd)
	got, err := st.GetDecision(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Chosen == nil || *got.Chosen != 1 {
		t.Fatalf("decision = %+v", got)
	}
}

func TestTUIDecideWithNothingOpen(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	u, _ := m.executeSlashCommand("/decide 1")
	if view := u.(Model).View(); !strings.Contains(view, "No question is waiting") {
		t.Fatalf("view:\n%s", view)
	}
}
