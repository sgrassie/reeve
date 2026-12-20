package coordinator

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/notify"
	"github.com/stuart/reeve/internal/store"
)

type recordingNotifier struct {
	mu     sync.Mutex
	events []notify.Event
}

func (r *recordingNotifier) Notify(_ context.Context, e notify.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return nil
}

func (r *recordingNotifier) list() []notify.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]notify.Event(nil), r.events...)
}

func TestWatcherNotifiesWhenASessionStartsWaiting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	coord, proj, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	rec := &recordingNotifier{}
	coord.SetNotifier(rec)

	// A session already waiting when the daemon starts is not news.
	if _, err := coord.AskUser(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator}, askInput()); err != nil {
		t.Fatal(err)
	}
	subID, ch := coord.bus.Subscribe(64)
	defer coord.bus.Unsubscribe(subID)
	coord.StartAttentionWatcher(ctx, 10*time.Millisecond, time.Hour)
	waitForAttention(t, ch, func(s attention.Snapshot) bool { return s.Sessions[sess.ID].State == attention.StateWaitingOnYou })
	time.Sleep(50 * time.Millisecond)
	if got := rec.list(); len(got) != 0 {
		t.Fatalf("startup notified: %+v", got)
	}

	_, other, err := coord.CreateSession(ctx, proj.RootPath, "Write docs", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.AskUser(ctx, mcpserver.RunScope{ProjectID: proj.ID, SessionID: other.ID, Role: store.RoleOrchestrator}, askInput()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(rec.list()) == 1 })
	e := rec.list()[0]
	if e.SessionID != other.ID || e.ProjectID != proj.ID || e.Title != "Write docs" || e.State != attention.StateWaitingOnYou {
		t.Fatalf("event = %+v", e)
	}
}
