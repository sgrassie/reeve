package store

import (
	"context"
	"slices"
	"sync"
	"testing"
)

func TestMemoryObserverHearsPutsAndPromotions(t *testing.T) {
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

	var mu sync.Mutex
	var heard []string
	s.SetMemoryObserver(func(projectID string) {
		mu.Lock()
		defer mu.Unlock()
		heard = append(heard, projectID)
	})

	entry, err := s.PutMemory(ctx, &MemoryEntry{ProjectID: proj.ID, TopicKey: "t", Content: "c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PromoteMemory(ctx, entry.ID, MemoryStatusCanonical); err != nil {
		t.Fatal(err)
	}
	// A failed write is not reported.
	if _, err := s.PromoteMemory(ctx, "mem_missing", MemoryStatusCanonical); err == nil {
		t.Fatal("expected ErrNotFound")
	}

	mu.Lock()
	defer mu.Unlock()
	if want := []string{proj.ID, proj.ID}; !slices.Equal(heard, want) {
		t.Fatalf("heard = %v, want %v", heard, want)
	}
}

func TestListRunMetaBySessionLeavesOutTheText(t *testing.T) {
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
	ws, err := s.CreateWorkspace(ctx, &Workspace{ProjectID: proj.ID, Name: "feat", Path: t.TempDir(), Branch: "feat"})
	if err != nil {
		t.Fatal(err)
	}
	run := &Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "claude", Role: RoleOrchestrator, Status: RunFailed, Prompt: "a long prompt", FinalOutput: "a long answer"}
	run, err = s.CreateRun(ctx, run)
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.ListRunMetaBySession(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("runs = %d", len(got))
	}
	r := got[0]
	if r.ID != run.ID || r.SessionID != sess.ID || r.Role != RoleOrchestrator || r.Status != RunFailed || r.StartedAt.IsZero() {
		t.Fatalf("meta = %+v", r)
	}
	if r.Prompt != "" || r.FinalOutput != "" {
		t.Fatalf("meta carried text: prompt=%q output=%q", r.Prompt, r.FinalOutput)
	}
}
