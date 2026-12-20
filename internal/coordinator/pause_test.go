package coordinator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

func TestSnoozeHidesASessionAndAPromptEndsIt(t *testing.T) {
	ctx := context.Background()
	c, _, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	captureOrchestrator(t, c)

	if _, err := c.SnoozeSession(ctx, sess.ID, time.Now().Add(-time.Minute)); err == nil {
		t.Fatal("snoozed into the past")
	}
	until := time.Now().Add(time.Hour)
	got, err := c.SnoozeSession(ctx, sess.ID, until)
	if err != nil || got.SnoozedUntil == nil {
		t.Fatalf("snooze = %+v, %v", got, err)
	}
	snap, _ := c.Attention(ctx)
	if st := snap.Sessions[sess.ID].State; st != attention.StateSnoozed {
		t.Fatalf("state = %q", st)
	}
	if got, err := c.UnsnoozeSession(ctx, sess.ID); err != nil || got.SnoozedUntil != nil {
		t.Fatalf("unsnooze = %+v, %v", got, err)
	}

	_, _ = c.SnoozeSession(ctx, sess.ID, until)
	if _, err := c.SendPrompt(ctx, sess.ID, "back to it"); err != nil {
		t.Fatal(err)
	}
	if s, _ := c.store.GetSession(ctx, sess.ID); s.SnoozedUntil != nil {
		t.Fatal("a prompt did not end the snooze")
	}
}

func TestPauseCancelsRunsAndRefusesNewOnesUntilResumed(t *testing.T) {
	ctx := context.Background()
	c, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	ad, _ := c.getAdapter("claude")
	started := make(chan struct{}, 1)
	ad.(*adapter.MockAdapter).SetHandler(func(ctx context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	run, err := c.StartPrompt(ctx, sess.ID, "long job")
	if err != nil {
		t.Fatal(err)
	}
	<-started

	if _, err := c.PauseProject(ctx, proj.ID, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		r, _ := c.store.GetRun(ctx, run.ID)
		return r.Status != store.RunRunning && r.Status != store.RunQueued
	})
	waitFor(t, func() bool { s, _ := c.store.GetSession(ctx, sess.ID); return s.Status != store.SessionRunning })

	if _, err := c.StartPrompt(ctx, sess.ID, "again"); !errors.Is(err, ErrProjectPaused) {
		t.Fatalf("prompt while paused: err = %v", err)
	}
	scope := mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator}
	if _, err := c.Delegate(ctx, scope, mcpserver.DelegateInput{Agent: "codex", Prompt: "x"}); !errors.Is(err, ErrProjectPaused) {
		t.Fatalf("delegate while paused: err = %v", err)
	}

	ad.(*adapter.MockAdapter).SetHandler(nil)
	if p, err := c.PauseProject(ctx, proj.ID, false); err != nil || p.Paused {
		t.Fatalf("resume = %+v, %v", p, err)
	}
	if _, err := c.SendPrompt(ctx, sess.ID, "again"); err != nil {
		t.Fatalf("prompt after resume: %v", err)
	}
}
