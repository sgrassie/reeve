package coordinator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

func TestAttachSessionHoldsItBusyUntilEnded(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	if _, err := coord.BeginAttach(ctx, sess.ID); err == nil || !strings.Contains(err.Error(), "nothing to resume") {
		t.Fatalf("a session with no conversation yet: %v", err)
	}
	if _, err := coord.SendPrompt(ctx, sess.ID, "hello"); err != nil {
		t.Fatal(err)
	}

	lease, err := coord.BeginAttach(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	mainWS, _ := coord.Store().GetWorkspaceByName(ctx, proj.ID, "main")
	if lease.SessionID != sess.ID || lease.AgentID != "claude" || lease.ExternalID == "" || lease.WorkspaceID != mainWS.ID || lease.Path != mainWS.Path {
		t.Fatalf("lease = %+v", lease)
	}
	if _, err := coord.SendPrompt(ctx, sess.ID, "again"); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("prompt while attached: %v", err)
	}
	if _, err := coord.BeginAttach(ctx, sess.ID); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("second attach: %v", err)
	}

	cp, err := coord.EndInteractive(ctx, lease.WorkspaceID, lease.ID)
	if err != nil || cp != nil {
		t.Fatalf("end: cp=%v err=%v (the main checkout is never checkpointed)", cp, err)
	}
	if _, err := coord.SendPrompt(ctx, sess.ID, "after"); err != nil {
		t.Fatalf("prompt after detaching: %v", err)
	}
	if _, err := coord.EndInteractive(ctx, lease.WorkspaceID, lease.ID); err == nil {
		t.Fatal("ending twice should fail")
	}
}

func TestAttachSessionRefusedWhileATurnRuns(t *testing.T) {
	ctx := context.Background()
	coord, _, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	if _, err := coord.SendPrompt(ctx, sess.ID, "hello"); err != nil {
		t.Fatal(err)
	}
	release, err := coord.acquireSession(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := coord.BeginAttach(ctx, sess.ID); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("err = %v", err)
	}
}

func TestAttachWorkerRunLocksAndCheckpointsItsWorktree(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	res, err := coord.Delegate(ctx, orchScope(proj, sess), mcpserver.DelegateInput{Agent: "codex", Model: "gpt-x", Prompt: "work", WorkspaceName: "wt/w"})
	if err != nil {
		t.Fatal(err)
	}
	runID := res.(map[string]any)["run_id"].(string)

	lease, err := coord.BeginAttach(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := coord.Store().GetWorkspace(ctx, lease.WorkspaceID)
	if ws.Name != "wt/w" || ws.LockRunID != lease.ID || lease.AgentID != "codex" || lease.Model != "gpt-x" || lease.ExternalID != "mock-ext-"+runID {
		t.Fatalf("lease = %+v, workspace = %+v", lease, ws)
	}
	if err := os.WriteFile(filepath.Join(ws.Path, "by-hand.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cp, err := coord.EndInteractive(ctx, lease.WorkspaceID, lease.ID)
	if err != nil || cp == nil {
		t.Fatalf("end: cp=%v err=%v", cp, err)
	}

	cmd, err := coord.InteractiveCommand(lease)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Path == "" || !strings.Contains(strings.Join(cmd.Args, " "), "--resume "+lease.ExternalID) {
		t.Fatalf("cmd = %v", cmd.Args)
	}
}

func TestAttachWorkerRunRefusedWhileItsWorktreeIsLocked(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	res, err := coord.Delegate(ctx, orchScope(proj, sess), mcpserver.DelegateInput{Agent: "codex", Prompt: "work", WorkspaceName: "wt/w"})
	if err != nil {
		t.Fatal(err)
	}
	runID := res.(map[string]any)["run_id"].(string)
	run, _ := coord.Store().GetRun(ctx, runID)
	if err := coord.Store().AcquireWorkspaceLock(ctx, run.WorkspaceID, "run_other"); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.BeginAttach(ctx, runID); !errors.Is(err, store.ErrWorkspaceLock) {
		t.Fatalf("err = %v", err)
	}
}

func TestAttachRejectsUnknownIDsAndOrchestratorRuns(t *testing.T) {
	ctx := context.Background()
	coord, _, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	if _, err := coord.BeginAttach(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	run, err := coord.SendPrompt(ctx, sess.ID, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.BeginAttach(ctx, run.ID); err == nil || !strings.Contains(err.Error(), sess.ID) {
		t.Fatalf("an orchestrator run should point at its session: %v", err)
	}
}
