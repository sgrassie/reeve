package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

func TestWorktreeCheckpointCommands(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"commit", "--allow-empty", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	cfg := config.Default()
	cfg.Daemon.DBPath = filepath.Join(t.TempDir(), "reeve.db")
	cfg.Daemon.WorktreeRoot = t.TempDir()
	st, err := store.Open(cfg.Daemon.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	coord, manager, err := initCoordinator(ctx, cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdRecommend(ctx, coord, manager, repo, nil); err == nil {
		t.Fatal("expected empty recommendation prompt error")
	}
	if err := cmdRecommend(ctx, coord, manager, repo, []string{"debug", "failing tests"}); err != nil {
		t.Fatalf("recommend: %v", err)
	}
	run := func(args ...string) error { return cmdWorktree(ctx, coord, manager, repo, args) }
	if err := run("checkpoint", "main", "first"); err != nil {
		t.Fatal(err)
	}
	_, ws, err := manager.EnsureProject(ctx, repo, cfg.Daemon.DefaultOrchestrator)
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.LatestCheckpoint(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "change.txt"), []byte("change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run("checkpoint", "main", "second"); err != nil {
		t.Fatal(err)
	}
	second, err := st.LatestCheckpoint(ctx, ws.ID)
	if err != nil || first.ID == second.ID {
		t.Fatalf("second checkpoint: %+v, %v", second, err)
	}
	for _, args := range [][]string{{"checkpoints", "main"}, {"compare", "main", first.ID, second.ID}, {"compare", "main", first.ID}} {
		if err := run(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if err := run("compare", "main", "missing"); err == nil {
		t.Fatal("expected unknown checkpoint error")
	}
}
