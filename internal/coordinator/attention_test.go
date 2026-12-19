package coordinator

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/store"
)

func failOrchestrator(t *testing.T, coord *Coordinator) {
	t.Helper()
	orch, _ := coord.getAdapter("claude")
	orch.(*adapter.MockAdapter).SetHandler(func(context.Context, adapter.RunRequest, func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		return nil, errors.New("agent crashed")
	})
}

func TestAttentionReportsFailedTurnsAndDraftMemory(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	failOrchestrator(t, coord)
	if _, err := coord.SendPrompt(ctx, sess.ID, "Break"); err == nil {
		t.Fatal("expected the turn to fail")
	}
	if _, err := coord.store.PutMemory(ctx, &store.MemoryEntry{ProjectID: proj.ID, TopicKey: "t", Kind: store.MemoryKindDecision, Status: store.MemoryStatusDraft, Content: "c", AuthorAgent: "codex"}); err != nil {
		t.Fatal(err)
	}

	snap, err := coord.Attention(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.Sessions[sess.ID].Reasons; !slices.Equal(got, []attention.Reason{attention.RunFailed}) {
		t.Fatalf("session reasons = %v", got)
	}
	want := []attention.Reason{attention.RunFailed, attention.DraftMemory}
	if got := snap.Projects[proj.ID].Reasons; !slices.Equal(got, want) {
		t.Fatalf("project reasons = %v, want %v", got, want)
	}
}

func TestAttentionWatcherPublishesChanges(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	coord, _, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	subID, ch := coord.bus.Subscribe(64)
	defer coord.bus.Unsubscribe(subID)
	coord.StartAttentionWatcher(ctx, 10*time.Millisecond, time.Hour)

	failOrchestrator(t, coord)
	_, _ = coord.SendPrompt(context.Background(), sess.ID, "Break")

	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("no attention.changed event")
		case env := <-ch:
			if env.Type != "attention.changed" {
				continue
			}
			snap, ok := env.Payload.(attention.Snapshot)
			if !ok {
				t.Fatalf("payload type %T", env.Payload)
			}
			if snap.Sessions[sess.ID].NeedsAttention {
				return
			}
		}
	}
}
