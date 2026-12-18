package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestMarkRunEscalated(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "reeve.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	proj, err := st.UpsertProject(ctx, "p", t.TempDir(), "main", "claude")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, &Workspace{ProjectID: proj.ID, Name: "feat", Path: t.TempDir(), Branch: "feat"})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := st.CreateSession(ctx, proj.ID, "t", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(role string) *Run {
		t.Helper()
		run, err := st.CreateRun(ctx, &Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "opencode", Model: "local", Role: role, Prompt: "implement it"})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateRunStatus(ctx, run.ID, RunCompleted, "", "", "", true); err != nil {
			t.Fatal(err)
		}
		return run
	}
	first := mk(RoleWorker)
	time.Sleep(5 * time.Millisecond)
	second := mk(RoleWorker)
	time.Sleep(5 * time.Millisecond)
	mk(RoleModelCall)
	_ = second
	if err := st.MarkRunEscalated(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopening must not re-run the migration.
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	outcomes, err := st.RecentRoutingOutcomes(ctx, proj.ID, time.Now().Add(-time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	escalated := 0
	for _, o := range outcomes {
		if o.Escalated {
			escalated++
		}
	}
	if len(outcomes) != 2 || escalated != 1 {
		t.Fatalf("outcomes = %+v, want two with one escalated", outcomes)
	}
}

// Runs created within the same clock tick must still list newest first.
func TestListRunsByWorkspaceBreaksTimestampTies(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "p", t.TempDir(), "main", "claude")
	ws, err := st.CreateWorkspace(ctx, &Workspace{ProjectID: proj.ID, Name: "feat", Path: t.TempDir(), Branch: "feat"})
	if err != nil {
		t.Fatal(err)
	}
	sess, _ := st.CreateSession(ctx, proj.ID, "t", "claude", "")
	var ids []string
	for range 6 {
		run, err := st.CreateRun(ctx, &Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "a", Role: RoleWorker, Prompt: "p"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, run.ID)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE runs SET started_at = '2026-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	runs, err := st.ListRunsByWorkspace(ctx, ws.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	for i, run := range runs {
		if want := ids[len(ids)-1-i]; run.ID != want {
			t.Fatalf("position %d = %s, want %s (newest first)", i, run.ID, want)
		}
	}
}
