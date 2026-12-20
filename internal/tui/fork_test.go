package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/store"
)

func lastTranscript(m Model) string {
	if len(m.transcript) == 0 {
		return ""
	}
	return m.transcript[len(m.transcript)-1].Text
}

func childrenOf(t *testing.T, st *store.Store, parent *store.Session) []*store.Session {
	t.Helper()
	all, err := st.ListSessions(context.Background(), parent.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	var out []*store.Session
	for _, s := range all {
		if s.ParentSessionID == parent.ID {
			out = append(out, s)
		}
	}
	return out
}

func TestTUIBtwStartsASideQuest(t *testing.T) {
	m, st := setupTestTUI(t)
	defer m.cancel()

	u, cmd := m.executeSlashCommand("/btw Check the flaky test")
	m = runCmd(t, u.(Model), cmd)
	kids := childrenOf(t, st, m.session)
	if len(kids) != 1 || kids[0].Title != "Check the flaky test" {
		t.Fatalf("children = %+v", kids)
	}
	if got := lastTranscript(m); !strings.Contains(got, kids[0].ID) {
		t.Fatalf("notice = %q", got)
	}
}

func TestTUIForkFromACheckpoint(t *testing.T) {
	m, st := setupTestTUI(t)
	defer m.cancel()
	ctx := context.Background()

	u, _ := m.executeSlashCommand("/fork")
	m = u.(Model)
	if got := lastTranscript(m); !strings.Contains(got, "Usage: /fork") {
		t.Fatalf("usage = %q", got)
	}

	workspaces, err := st.ListWorkspaces(ctx, m.project.ID)
	if err != nil || len(workspaces) == 0 {
		t.Fatalf("workspaces = %v, %v", workspaces, err)
	}
	cp, err := m.cl.CreateCheckpoint(ctx, workspaces[0].ID, "before")
	if err != nil {
		t.Fatal(err)
	}
	u, cmd := m.executeSlashCommand("/fork " + cp.ID + " Try another way")
	m = runCmd(t, u.(Model), cmd)
	kids := childrenOf(t, st, m.session)
	if len(kids) != 1 || kids[0].ForkCheckpointID != cp.ID || kids[0].Title != "Try another way" {
		t.Fatalf("children = %+v", kids)
	}
	if got := lastTranscript(m); !strings.Contains(got, kids[0].ForkWorkspaceID) && !strings.Contains(got, "wt/fork-") {
		t.Fatalf("notice = %q", got)
	}
}

func TestTUIInstructionsShowsTheProjectBrief(t *testing.T) {
	m, st := setupTestTUI(t)
	defer m.cancel()

	u, cmd := m.executeSlashCommand("/instructions")
	m = runCmd(t, u.(Model), cmd)
	if got := lastTranscript(m); !strings.Contains(got, "reeve instructions edit") {
		t.Fatalf("empty notice = %q", got)
	}
	if _, err := st.PutInstructions(context.Background(), m.project.ID, "Use British English.", 0); err != nil {
		t.Fatal(err)
	}
	u, cmd = m.executeSlashCommand("/instructions")
	m = runCmd(t, u.(Model), cmd)
	if got := lastTranscript(m); !strings.Contains(got, "Use British English.") || !strings.Contains(got, "version 1") {
		t.Fatalf("notice = %q", got)
	}
}

func TestTUIOutputsListsTheProjectOutputs(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()

	u, cmd := m.executeSlashCommand("/outputs")
	m = runCmd(t, u.(Model), cmd)
	if got := lastTranscript(m); !strings.Contains(got, "No outputs yet") {
		t.Fatalf("empty notice = %q", got)
	}
	if _, err := m.cl.UploadOutput(context.Background(), m.project.ID, "reports/perf.md", []byte("# Perf")); err != nil {
		t.Fatal(err)
	}
	u, cmd = m.executeSlashCommand("/outputs")
	m = runCmd(t, u.(Model), cmd)
	if got := lastTranscript(m); !strings.Contains(got, "reports/perf.md") || !strings.Contains(got, "reeve outputs get") {
		t.Fatalf("notice = %q", got)
	}
}
