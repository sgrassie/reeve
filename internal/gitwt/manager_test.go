package gitwt

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/mousagetes/internal/store"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	if _, err := runGit(ctx, dir, nil, "init", "-b", "main"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, dir, nil, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, dir, gitAuthorEnv(), "commit", "-m", "initial"); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestWorktreeCheckpointRollbackAndMerge(t *testing.T) {
	ctx := context.Background()
	repoDir := initTestRepo(t)
	wtRoot := t.TempDir()

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mgr := NewManager(st, wtRoot)
	proj, mainWS, err := mgr.EnsureProject(ctx, repoDir, "claude")
	if err != nil {
		t.Fatalf("EnsureProject: %v", err)
	}
	if !mainWS.IsMain || proj.DefaultBranch != "main" {
		t.Fatalf("unexpected project/mainWS: %+v / %+v", proj, mainWS)
	}

	ws, err := mgr.CreateWorktree(ctx, proj, "wt/auth-refactor")
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}

	// Injected MCP config should stay excluded from git status & checkpoints.
	if err := mgr.EnsurePrivateExclude(ctx, ws.Path, ".agents/mcp_config.json"); err != nil {
		t.Fatalf("EnsurePrivateExclude: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(ws.Path, ".agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Path, ".agents", "mcp_config.json"), []byte(`{"mcpServers":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Simulate Agent 1 (Claude) writing auth.go and checkpointing before handoff.
	authFile := filepath.Join(ws.Path, "auth.go")
	if err := os.WriteFile(authFile, []byte("package auth\n// v1 by claude\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cp1, err := mgr.Checkpoint(ctx, ws, "run_claude", "claude drafted auth.go")
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if strings.Contains(cp1.DiffStat, "mcp_config.json") {
		t.Fatalf("injected MCP config leaked into checkpoint diff: %s", cp1.DiffStat)
	}
	if !strings.Contains(cp1.DiffStat, "auth.go") {
		t.Fatalf("expected auth.go in checkpoint diff stat, got %q", cp1.DiffStat)
	}

	// Simulate Agent 2 (Codex) making a bad edit and rolling back to Claude's checkpoint.
	if err := os.WriteFile(authFile, []byte("package auth\n// broken edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Path, "stray.txt"), []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Rollback(ctx, ws, cp1.ID); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	got, err := os.ReadFile(authFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "v1 by claude") {
		t.Fatalf("expected rollback to restore claude's file, got %q", string(got))
	}
	if _, err := os.Stat(filepath.Join(ws.Path, "stray.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected stray.txt to be removed on rollback")
	}

	// Build a handoff packet and verify it describes the worktree state.
	packet, err := mgr.HandoffPacket(ctx, ws, "Finish JWT verification tests")
	if err != nil {
		t.Fatalf("HandoffPacket: %v", err)
	}
	if !strings.Contains(packet, "wt/auth-refactor") || !strings.Contains(packet, "Finish JWT verification tests") {
		t.Fatalf("unexpected handoff packet:\n%s", packet)
	}

	// Merge worktree into main.
	mergedSHA, err := mgr.Merge(ctx, proj, ws, "squash")
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if mergedSHA == "" {
		t.Fatalf("expected merged commit SHA")
	}
	mergedAuth, err := os.ReadFile(filepath.Join(repoDir, "auth.go"))
	if err != nil {
		t.Fatalf("expected auth.go on main after merge: %v", err)
	}
	if !strings.Contains(string(mergedAuth), "v1 by claude") {
		t.Fatalf("unexpected merged file content: %q", string(mergedAuth))
	}
}
