package coordinator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

// TestPromptSurvivesCallerCancel checks that an orchestrator turn keeps running
// when the client that started it goes away.
func TestPromptSurvivesCallerCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	coord, _, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	coord.RegisterAdapter(adapter.NewMock("claude", "claude-sub", func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &adapter.RunResult{ExternalID: "ext-1", FinalOutput: "done"}, nil
	}))

	callerCtx, cancelCaller := context.WithCancel(context.Background())
	type result struct {
		run *store.Run
		err error
	}
	done := make(chan result, 1)
	go func() {
		run, err := coord.SendPrompt(callerCtx, sess.ID, "hello")
		done <- result{run, err}
	}()
	<-started
	cancelCaller()
	time.Sleep(20 * time.Millisecond)
	close(release)

	res := <-done
	if res.err != nil {
		t.Fatalf("SendPrompt: %v", res.err)
	}
	if res.run.Status != store.RunCompleted {
		t.Fatalf("run status = %q, want %q", res.run.Status, store.RunCompleted)
	}
	got, err := coord.Store().GetSession(context.Background(), sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.SessionIdle {
		t.Fatalf("session status = %q, want %q", got.Status, store.SessionIdle)
	}
}

// TestShutdownCancelsRunsAndReleasesLock checks that Shutdown cancels a live
// async worker and waits until it has checkpointed and released its lock.
func TestShutdownCancelsRunsAndReleasesLock(t *testing.T) {
	ctx := context.Background()
	started := make(chan struct{})
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		if err := os.WriteFile(filepath.Join(req.WorkDir, "work.txt"), []byte("partial\n"), 0o644); err != nil {
			return nil, err
		}
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	coord, proj, sess := newTestCoordinator(t, 2, worker)

	res, err := coord.Delegate(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator},
		mcpserver.DelegateInput{Agent: "codex", Prompt: "work", WorkspaceName: "feat", Async: true})
	if err != nil {
		t.Fatal(err)
	}
	runID := res.(map[string]any)["run_id"].(string)
	<-started

	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := coord.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	run, err := coord.Store().GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunCancelled {
		t.Fatalf("run status = %q, want %q", run.Status, store.RunCancelled)
	}
	ws, err := coord.Store().GetWorkspace(ctx, run.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if ws.LockRunID != "" {
		t.Fatalf("workspace still locked by %q", ws.LockRunID)
	}
	cps, err := coord.Store().ListCheckpoints(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cps) == 0 {
		t.Fatal("expected a checkpoint after shutdown")
	}
}

// TestShutdownDeadline checks that Shutdown gives up at its deadline when a
// run ignores cancellation.
func TestShutdownDeadline(t *testing.T) {
	ctx := context.Background()
	started := make(chan struct{})
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		close(started)
		time.Sleep(500 * time.Millisecond)
		return &adapter.RunResult{FinalOutput: "late"}, nil
	})
	coord, proj, sess := newTestCoordinator(t, 2, worker)

	if _, err := coord.Delegate(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator},
		mcpserver.DelegateInput{Agent: "codex", Prompt: "read", WorkspaceMode: "read_only", Async: true}); err != nil {
		t.Fatal(err)
	}
	<-started

	shortCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := coord.Shutdown(shortCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown = %v, want %v", err, context.DeadlineExceeded)
	}

	// Let the stubborn run finish so it does not outlive the test's store.
	longCtx, cancelLong := context.WithTimeout(ctx, 5*time.Second)
	defer cancelLong()
	if err := coord.Shutdown(longCtx); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
}

// TestPromptAfterShutdown checks that a turn started after shutdown is
// cancelled at once and does not leave the session running.
func TestPromptAfterShutdown(t *testing.T) {
	ctx := context.Background()
	ran := make(chan struct{}, 1)
	coord, _, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	coord.RegisterAdapter(adapter.NewMock("claude", "claude-sub", func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		ran <- struct{}{}
		return &adapter.RunResult{FinalOutput: "should not run"}, nil
	}))
	if err := coord.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	run, err := coord.SendPrompt(ctx, sess.ID, "hello")
	if err == nil {
		t.Fatal("SendPrompt after Shutdown returned no error")
	}
	if run == nil {
		t.Fatalf("SendPrompt returned no run (err: %v)", err)
	}
	got, err := coord.Store().GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.RunCancelled {
		t.Fatalf("run status = %q, want %q", got.Status, store.RunCancelled)
	}
	s, err := coord.Store().GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status == store.SessionRunning {
		t.Fatal("session left running after shutdown")
	}
	select {
	case <-ran:
		t.Fatal("orchestrator adapter ran after shutdown")
	default:
	}
}

func TestShutdownTwice(t *testing.T) {
	coord, _, _ := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	ctx := context.Background()
	if err := coord.Shutdown(ctx); err != nil {
		t.Fatalf("first Shutdown: %v", err)
	}
	if err := coord.Shutdown(ctx); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
}
