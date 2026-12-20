package coordinator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/store"
)

func TestResolveSessionMovesItToResolved(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	coord, _, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	subID, ch := coord.bus.Subscribe(64)
	defer coord.bus.Unsubscribe(subID)
	coord.StartAttentionWatcher(ctx, 10*time.Millisecond, time.Hour)

	got, err := coord.ResolveSession(ctx, sess.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Resolved {
		t.Fatal("returned session is not resolved")
	}
	waitForAttention(t, ch, func(s attention.Snapshot) bool { return s.Sessions[sess.ID].State == attention.StateResolved })

	if _, err := coord.ResolveSession(ctx, sess.ID, false); err != nil {
		t.Fatal(err)
	}
	waitForAttention(t, ch, func(s attention.Snapshot) bool { return s.Sessions[sess.ID].State == attention.StateIdle })
}

func TestResolveUnknownSessionIsNotFound(t *testing.T) {
	coord, _, _ := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	if _, err := coord.ResolveSession(context.Background(), "ses_missing", true); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestPromptReopensAResolvedSession(t *testing.T) {
	ctx := context.Background()
	coord, _, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	if _, err := coord.ResolveSession(ctx, sess.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.SendPrompt(ctx, sess.ID, "one more thing"); err != nil {
		t.Fatal(err)
	}
	got, err := coord.store.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Resolved {
		t.Fatal("a new prompt left the session resolved")
	}
}
