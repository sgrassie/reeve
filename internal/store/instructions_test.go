package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestInstructionsAreVersionedPerProject(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, err := st.UpsertProject(ctx, "demo", t.TempDir(), "main", "claude")
	if err != nil {
		t.Fatal(err)
	}

	if got, err := st.GetInstructions(ctx, proj.ID); err != nil || got.Version != 0 || got.Body != "" {
		t.Fatalf("empty instructions = %+v, %v", got, err)
	}

	v1, err := st.PutInstructions(ctx, proj.ID, "  Ship small PRs.\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	if v1.Version != 1 || v1.Body != "Ship small PRs." || v1.ProjectID != proj.ID {
		t.Fatalf("v1 = %+v", v1)
	}
	if _, err := st.PutInstructions(ctx, proj.ID, "stale edit", 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale base version: err = %v, want ErrConflict", err)
	}
	v2, err := st.PutInstructions(ctx, proj.ID, "Ship small PRs. Use British English.", 1)
	if err != nil || v2.Version != 2 {
		t.Fatalf("v2 = %+v, %v", v2, err)
	}

	got, err := st.GetInstructions(ctx, proj.ID)
	if err != nil || got.Version != 2 || !strings.Contains(got.Body, "British") {
		t.Fatalf("latest = %+v, %v", got, err)
	}
	old, err := st.GetInstructionsVersion(ctx, proj.ID, 1)
	if err != nil || old.Body != "Ship small PRs." {
		t.Fatalf("v1 lookup = %+v, %v", old, err)
	}
	if _, err := st.GetInstructionsVersion(ctx, proj.ID, 9); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing version: err = %v", err)
	}
	history, err := st.ListInstructionVersions(ctx, proj.ID)
	if err != nil || len(history) != 2 || history[0].Version != 2 {
		t.Fatalf("history = %+v, %v", history, err)
	}

	if _, err := st.PutInstructions(ctx, proj.ID, strings.Repeat("x", MaxInstructionsBytes+1), 2); err == nil || errors.Is(err, ErrConflict) {
		t.Fatalf("oversized body: err = %v, want a validation error", err)
	}
	if _, err := st.PutInstructions(ctx, "proj_missing", "x", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown project: err = %v, want ErrNotFound", err)
	}

	// Clearing the instructions is a new, empty version.
	cleared, err := st.PutInstructions(ctx, proj.ID, "   ", 2)
	if err != nil || cleared.Version != 3 || cleared.Body != "" {
		t.Fatalf("cleared = %+v, %v", cleared, err)
	}
}
