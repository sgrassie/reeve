package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSessionSnoozeAndProjectPauseRoundTrip(t *testing.T) {
	ctx := context.Background()
	st, _ := Open(":memory:")
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "demo", t.TempDir(), "main", "claude")
	sess, _ := st.CreateSession(ctx, proj.ID, "Fix login", "claude", "")
	if sess.SnoozedUntil != nil || proj.Paused {
		t.Fatalf("defaults: %+v %+v", sess, proj)
	}

	until := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	if err := st.SetSessionSnooze(ctx, sess.ID, &until); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetSession(ctx, sess.ID)
	if got.SnoozedUntil == nil || !got.SnoozedUntil.Equal(until) {
		t.Fatalf("snoozed until = %v", got.SnoozedUntil)
	}
	if listed, _ := st.ListSessions(ctx, proj.ID); listed[0].SnoozedUntil == nil {
		t.Fatal("list lost the snooze")
	}
	if err := st.SetSessionSnooze(ctx, sess.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetSession(ctx, sess.ID); got.SnoozedUntil != nil {
		t.Fatalf("not cleared: %v", got.SnoozedUntil)
	}
	if err := st.SetSessionSnooze(ctx, "sess_missing", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing session: %v", err)
	}

	if err := st.SetProjectPaused(ctx, proj.ID, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetProject(ctx, proj.ID); !got.Paused {
		t.Fatal("not paused")
	}
	if err := st.SetProjectPaused(ctx, "proj_missing", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing project: %v", err)
	}
}
