package coordinator

import (
	"context"
	"errors"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/store"
)

func TestStartPromptReturnsRunningRunAndFinishesInBackground(t *testing.T) {
	ctx := context.Background()
	coord, _, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	release := make(chan struct{})
	orch, _ := coord.getAdapter("claude")
	orch.(*adapter.MockAdapter).SetHandler(func(ctx context.Context, _ adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &adapter.RunResult{FinalOutput: "finished"}, nil
	})

	run, err := coord.StartPrompt(ctx, sess.ID, "Do it later")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunRunning || run.Role != store.RoleOrchestrator {
		t.Fatalf("started run = %+v", run)
	}
	if _, err := coord.StartPrompt(ctx, sess.ID, "Second"); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("second prompt while busy: %v", err)
	}

	close(release)
	waitFor(t, func() bool {
		r, err := coord.store.GetRun(ctx, run.ID)
		return err == nil && r.Status == store.RunCompleted && r.FinalOutput == "finished"
	})
	waitFor(t, func() bool {
		s, err := coord.store.GetSession(ctx, sess.ID)
		return err == nil && s.Status == store.SessionIdle
	})
}

func TestStartPromptRunIsCancelledOnShutdown(t *testing.T) {
	ctx := context.Background()
	coord, _, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	orch, _ := coord.getAdapter("claude")
	orch.(*adapter.MockAdapter).SetHandler(func(ctx context.Context, _ adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	run, err := coord.StartPrompt(ctx, sess.ID, "Block")
	if err != nil {
		t.Fatal(err)
	}
	if err := coord.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	r, err := coord.store.GetRun(ctx, run.ID)
	if err != nil || r.Status == store.RunRunning {
		t.Fatalf("run after shutdown = %+v, err %v", r, err)
	}
}
