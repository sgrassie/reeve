package coordinator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

// seedStale delegates once to create a worktree, then seeds a running run, a
// held lock, an uncommitted file and a running session, as a crash would leave.
func seedStale(t *testing.T) (*Coordinator, *store.Workspace, *store.Run, *store.Session) {
	t.Helper()
	ctx := context.Background()
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		if err := os.WriteFile(filepath.Join(req.WorkDir, "a.txt"), []byte("a\n"), 0o644); err != nil {
			return nil, err
		}
		return &adapter.RunResult{FinalOutput: "ok"}, nil
	})
	coord, proj, sess := newTestCoordinator(t, 2, worker)
	res, err := coord.Delegate(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator},
		mcpserver.DelegateInput{Agent: "codex", Prompt: "work", WorkspaceName: "feat"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := coord.Store().GetRun(ctx, res.(map[string]any)["run_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	ws, err := coord.Store().GetWorkspace(ctx, first.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := coord.Store().CreateRun(ctx, &store.Run{
		SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "codex", Role: store.RoleWorker,
		Status: store.RunRunning, Prompt: "stale",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := coord.Store().AcquireWorkspaceLock(ctx, ws.ID, stale.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Path, "dirty.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := coord.Store().UpdateSessionState(ctx, sess.ID, store.SessionRunning, ""); err != nil {
		t.Fatal(err)
	}
	return coord, ws, stale, sess
}

func TestRecoverRepairsState(t *testing.T) {
	ctx := context.Background()
	coord, ws, stale, _ := seedStale(t)

	stats := coord.RecoverInterrupted(ctx)
	if want := (RecoveryStats{WorkspacesUnlocked: 1, RunsFailed: 1, SessionsReset: 1}); stats != want {
		t.Fatalf("stats = %+v, want %+v", stats, want)
	}
	run, err := coord.Store().GetRun(ctx, stale.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunFailed || run.ErrorText != "interrupted by daemon restart" {
		t.Fatalf("run = %q / %q", run.Status, run.ErrorText)
	}
	got, err := coord.Store().GetWorkspace(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LockRunID != "" {
		t.Fatalf("workspace still locked by %q", got.LockRunID)
	}
	cps, err := coord.Store().ListCheckpoints(ctx, ws.ID)
	if err != nil || len(cps) == 0 {
		t.Fatalf("checkpoints = %v, err %v", cps, err)
	}
	if cps[0].Summary != "recovered after daemon restart" {
		t.Fatalf("newest checkpoint summary = %q", cps[0].Summary)
	}
}

func TestRecoverMissingWorktree(t *testing.T) {
	ctx := context.Background()
	coord, ws, _, _ := seedStale(t)
	if err := os.RemoveAll(ws.Path); err != nil {
		t.Fatal(err)
	}
	stats := coord.RecoverInterrupted(ctx)
	if stats.WorkspacesUnlocked != 1 || stats.RunsFailed != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	got, err := coord.Store().GetWorkspace(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LockRunID != "" {
		t.Fatalf("workspace still locked by %q", got.LockRunID)
	}
}

// startSleeper starts a process group leader that is always reaped on cleanup.
func startSleeper(t *testing.T) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-exited
	})
	return cmd, exited
}

func seedProcess(t *testing.T, coord *Coordinator, proj *store.Project, sess *store.Session, pid int, startedAt string) {
	t.Helper()
	ctx := context.Background()
	wss, err := coord.Store().ListWorkspaces(ctx, proj.ID)
	if err != nil || len(wss) == 0 {
		t.Fatalf("workspaces = %v, err %v", wss, err)
	}
	run, err := coord.Store().CreateRun(ctx, &store.Run{
		SessionID: sess.ID, WorkspaceID: wss[0].ID, AgentID: "codex", Role: store.RoleWorker,
		Status: store.RunRunning, Prompt: "proc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := coord.Store().RecordRunProcess(ctx, run.ID, pid, startedAt); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverKillsMatchingProcess(t *testing.T) {
	coord, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	cmd, exited := startSleeper(t)
	started, err := adapter.ProcessStartTime(context.Background(), cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	seedProcess(t, coord, proj, sess, cmd.Process.Pid, started)

	stats := coord.RecoverInterrupted(context.Background())
	if stats.ProcessesKilled != 1 {
		t.Fatalf("ProcessesKilled = %d, want 1", stats.ProcessesKilled)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("process still alive after recovery")
	}
	if left, _ := coord.Store().ListRunProcesses(context.Background()); len(left) != 0 {
		t.Fatalf("run_processes not cleared: %v", left)
	}
}

func TestRecoverSparesMismatchedProcess(t *testing.T) {
	coord, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	cmd, exited := startSleeper(t)
	seedProcess(t, coord, proj, sess, cmd.Process.Pid, "Thu Jan  1 00:00:00 1970")

	stats := coord.RecoverInterrupted(context.Background())
	if stats.ProcessesKilled != 0 {
		t.Fatalf("ProcessesKilled = %d, want 0", stats.ProcessesKilled)
	}
	select {
	case <-exited:
		t.Fatal("mismatched process was killed")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestRecoverNoop(t *testing.T) {
	coord, _, _ := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	if stats := coord.RecoverInterrupted(context.Background()); stats != (RecoveryStats{}) {
		t.Fatalf("stats = %+v, want zero", stats)
	}
}

// TestRunRecordsAndClearsProcess pins the executeRun wiring: the agent PID is
// recorded while the run is live and removed once it finishes.
func TestRunRecordsAndClearsProcess(t *testing.T) {
	ctx := context.Background()
	started := make(chan int, 1)
	release := make(chan struct{})
	worker := adapter.NewMock("codex", "codex-sub", func(hctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		cmd, _ := startSleeper(t)
		if req.OnProcessStart == nil {
			t.Error("OnProcessStart is nil")
		} else {
			req.OnProcessStart(cmd.Process.Pid)
		}
		started <- cmd.Process.Pid
		select {
		case <-release:
		case <-hctx.Done():
			return nil, hctx.Err()
		}
		return &adapter.RunResult{FinalOutput: "ok"}, nil
	})
	coord, proj, sess := newTestCoordinator(t, 2, worker)
	res, err := coord.Delegate(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator},
		mcpserver.DelegateInput{Agent: "codex", Prompt: "work", WorkspaceName: "feat", Async: true})
	if err != nil {
		t.Fatal(err)
	}
	runID := res.(map[string]any)["run_id"].(string)
	var pid int
	select {
	case pid = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("handler never started")
	}

	procs, err := coord.Store().ListRunProcesses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(procs) != 1 || procs[0].RunID != runID || procs[0].PID != pid {
		t.Fatalf("run processes = %+v, want one for %s pid %d", procs, runID, pid)
	}
	want, err := adapter.ProcessStartTime(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	if procs[0].StartedAt != want {
		t.Fatalf("StartedAt = %q, want %q", procs[0].StartedAt, want)
	}

	close(release)
	waitFor(t, func() bool {
		r, err := coord.Store().GetRun(ctx, runID)
		return err == nil && r.Status == store.RunCompleted
	})
	waitFor(t, func() bool {
		left, err := coord.Store().ListRunProcesses(ctx)
		return err == nil && len(left) == 0
	})
}
