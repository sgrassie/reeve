package store

import (
	"context"
	"errors"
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
	if _, err := st.LatestWorkerRun(ctx, ws.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty workspace: %v", err)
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
	latest, err := st.LatestWorkerRun(ctx, ws.ID)
	if err != nil || latest.ID != second.ID {
		t.Fatalf("latest worker run = %+v, %v; want %s", latest, err, second.ID)
	}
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
