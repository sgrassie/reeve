package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/store"
)

func TestTUIShowsChecklistProgressAndDetails(t *testing.T) {
	m, st := setupTestTUI(t)
	defer m.cancel()
	if strings.Contains(m.View(), "☑") {
		t.Fatal("progress shown before any checklist")
	}
	if _, err := st.PutChecklist(context.Background(), &store.Checklist{SessionID: m.session.ID, Title: "Fix login", Steps: []store.ChecklistStep{
		{Text: "Reproduce", Status: store.StepDone}, {Text: "Write the fix", Status: store.StepActive}, {Text: "Run tests", Status: store.StepPending},
	}}); err != nil {
		t.Fatal(err)
	}
	m = runCmd(t, m, m.fetchStateCmd())
	if view := m.View(); !strings.Contains(view, "☑ 1/3") {
		t.Fatalf("top bar lacks progress:\n%s", view)
	}

	u, _ := m.executeSlashCommand("/progress")
	view := u.(Model).View()
	for _, want := range []string{"Fix login", "✓ Reproduce", "✱ Write the fix", "○ Run tests"} {
		if !strings.Contains(view, want) {
			t.Fatalf("/progress lacks %q:\n%s", want, view)
		}
	}
}
