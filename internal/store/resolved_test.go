package store

import (
	"context"
	"errors"
	"testing"
)

func TestSessionResolvedRoundTrips(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	proj, err := s.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.CreateSession(ctx, proj.ID, "chat", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Resolved {
		t.Fatal("new session is resolved")
	}

	if err := s.SetSessionResolved(ctx, sess.ID, true); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Resolved {
		t.Fatal("GetSession: resolved not persisted")
	}
	list, err := s.ListSessions(ctx, proj.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].Resolved {
		t.Fatalf("ListSessions = %+v", list)
	}

	if err := s.SetSessionResolved(ctx, sess.ID, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetSession(ctx, sess.ID); got.Resolved {
		t.Fatal("reopen not persisted")
	}

	if err := s.SetSessionResolved(ctx, "ses_missing", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing session err = %v, want ErrNotFound", err)
	}
}

func TestSessionOriginRoundTrips(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	proj, _ := s.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	parent, _ := s.CreateSession(ctx, proj.ID, "parent", "claude", "")
	child, _ := s.CreateSession(ctx, proj.ID, "child", "claude", "")
	if err := s.SetSessionOrigin(ctx, child.ID, parent.ID, "chk_1", "ws_1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSession(ctx, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ParentSessionID != parent.ID || got.ForkCheckpointID != "chk_1" || got.ForkWorkspaceID != "ws_1" {
		t.Fatalf("session = %+v", got)
	}
	if err := s.SetSessionOrigin(ctx, "ses_missing", parent.ID, "", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing err = %v", err)
	}
}
