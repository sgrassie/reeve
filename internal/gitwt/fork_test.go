package gitwt

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stuart/reeve/internal/store"
)

func TestWorktreeFromACheckpointStartsWithItsFiles(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mgr := NewManager(st, t.TempDir())
	proj, _, err := mgr.EnsureProject(ctx, repoDir, "claude")
	if err != nil {
		t.Fatal(err)
	}
	src, err := mgr.CreateWorktree(ctx, proj, "wt/original")
	if err != nil {
		t.Fatal(err)
	}
	// Tracked edit plus an untracked file, both captured by the checkpoint.
	if err := os.WriteFile(filepath.Join(src.Path, "README.md"), []byte("# demo v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src.Path, "new.go"), []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cp, err := mgr.Checkpoint(ctx, src, "", "before fork")
	if err != nil {
		t.Fatal(err)
	}
	// Later work in the original must not reach the fork.
	if err := os.WriteFile(filepath.Join(src.Path, "later.go"), []byte("package demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fork, err := mgr.CreateWorktreeFromCheckpoint(ctx, proj, "wt/fork", cp)
	if err != nil {
		t.Fatal(err)
	}
	if fork.BaseCommit != cp.CommitSHA || fork.Path == src.Path || fork.Branch == src.Branch {
		t.Fatalf("fork = %+v", fork)
	}
	readme, err := os.ReadFile(filepath.Join(fork.Path, "README.md"))
	if err != nil || string(readme) != "# demo v2\n" {
		t.Fatalf("README = %q, %v", readme, err)
	}
	if _, err := os.Stat(filepath.Join(fork.Path, "new.go")); err != nil {
		t.Fatalf("untracked file from the checkpoint missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fork.Path, "later.go")); !os.IsNotExist(err) {
		t.Fatalf("later work leaked into the fork: %v", err)
	}
	if status, _ := runGit(ctx, fork.Path, nil, "status", "--porcelain"); status != "" {
		t.Fatalf("fork starts dirty: %q", status)
	}
}
