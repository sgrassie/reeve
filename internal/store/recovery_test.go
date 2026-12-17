package store

import (
	"context"
	"testing"
)

func recoveryFixture(t *testing.T) (*Store, *Project, *Workspace, *Session) {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	ctx := context.Background()
	proj, err := s.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	if err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
	ws, err := s.CreateWorkspace(ctx, &Workspace{ProjectID: proj.ID, Name: "main", Path: "/tmp/demo", Branch: "main", IsMain: true})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	sess, err := s.CreateSession(ctx, proj.ID, "t", "claude", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	return s, proj, ws, sess
}

func seedRun(t *testing.T, s *Store, sess *Session, ws *Workspace, status string) *Run {
	t.Helper()
	r, err := s.CreateRun(context.Background(), &Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "mock", Role: "worker", Status: status})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	return r
}

func TestRunProcessRoundTrip(t *testing.T) {
	s, _, ws, sess := recoveryFixture(t)
	ctx := context.Background()
	r := seedRun(t, s, sess, ws, RunRunning)

	if err := s.RecordRunProcess(ctx, r.ID, 100, "start-a"); err != nil {
		t.Fatalf("RecordRunProcess: %v", err)
	}
	if err := s.RecordRunProcess(ctx, r.ID, 200, "start-b"); err != nil {
		t.Fatalf("RecordRunProcess second: %v", err)
	}
	got, err := s.ListRunProcesses(ctx)
	if err != nil {
		t.Fatalf("ListRunProcesses: %v", err)
	}
	if len(got) != 1 || got[0].RunID != r.ID || got[0].PID != 200 || got[0].StartedAt != "start-b" {
		t.Fatalf("unexpected processes: %+v", got)
	}
	if err := s.DeleteRunProcess(ctx, r.ID); err != nil {
		t.Fatalf("DeleteRunProcess: %v", err)
	}
	got, err = s.ListRunProcesses(ctx)
	if err != nil {
		t.Fatalf("ListRunProcesses: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty list, got %+v", got)
	}
}

func TestFailInterruptedRuns(t *testing.T) {
	s, _, ws, sess := recoveryFixture(t)
	ctx := context.Background()
	running := seedRun(t, s, sess, ws, RunRunning)
	queued := seedRun(t, s, sess, ws, RunQueued)
	done := seedRun(t, s, sess, ws, RunCompleted)

	n, err := s.FailInterruptedRuns(ctx, "interrupted by daemon restart")
	if err != nil {
		t.Fatalf("FailInterruptedRuns: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 runs failed, got %d", n)
	}
	for _, id := range []string{running.ID, queued.ID} {
		r, err := s.GetRun(ctx, id)
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if r.Status != RunFailed || r.ErrorText != "interrupted by daemon restart" || r.EndedAt == nil {
			t.Fatalf("run %s not failed correctly: %+v", id, r)
		}
	}
	r, err := s.GetRun(ctx, done.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if r.Status != RunCompleted || r.ErrorText != "" || r.EndedAt != nil {
		t.Fatalf("completed run changed: %+v", r)
	}
}

func TestResetRunningSessions(t *testing.T) {
	s, _, _, sess := recoveryFixture(t)
	ctx := context.Background()
	if err := s.UpdateSessionState(ctx, sess.ID, SessionRunning, "ext-1"); err != nil {
		t.Fatalf("UpdateSessionState: %v", err)
	}
	n, err := s.ResetRunningSessions(ctx)
	if err != nil {
		t.Fatalf("ResetRunningSessions: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected 1 session reset, got %d", n)
	}
	got, err := s.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.Status != SessionIdle || got.OrchestratorExtID != "ext-1" {
		t.Fatalf("unexpected session: %+v", got)
	}
}

func TestListLockedWorkspaces(t *testing.T) {
	s, proj, ws, sess := recoveryFixture(t)
	ctx := context.Background()
	other, err := s.CreateWorkspace(ctx, &Workspace{ProjectID: proj.ID, Name: "feat", Path: "/tmp/demo-feat", Branch: "feat"})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	r := seedRun(t, s, sess, other, RunRunning)
	if err := s.AcquireWorkspaceLock(ctx, other.ID, r.ID); err != nil {
		t.Fatalf("AcquireWorkspaceLock: %v", err)
	}
	got, err := s.ListLockedWorkspaces(ctx)
	if err != nil {
		t.Fatalf("ListLockedWorkspaces: %v", err)
	}
	if len(got) != 1 || got[0].ID != other.ID || got[0].LockRunID != r.ID {
		t.Fatalf("unexpected locked workspaces (unlocked was %s): %+v", ws.ID, got)
	}
}
