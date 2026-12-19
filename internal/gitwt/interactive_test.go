package gitwt

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stuart/reeve/internal/store"
)

func TestCheckpointIfChangedSkipsAnUnchangedTree(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mgr := NewManager(st, t.TempDir())
	proj, _, err := mgr.EnsureProject(ctx, initTestRepo(t), "claude")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := mgr.CreateWorktree(ctx, proj, "wt/shell")
	if err != nil {
		t.Fatal(err)
	}

	// A clean worktree with no checkpoints matches HEAD.
	cp, err := mgr.CheckpointIfChanged(ctx, ws, "lease", "interactive shell")
	if err != nil || cp != nil {
		t.Fatalf("clean worktree: cp=%v err=%v", cp, err)
	}

	if err := os.WriteFile(filepath.Join(ws.Path, "hand.txt"), []byte("edited by hand\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cp, err = mgr.CheckpointIfChanged(ctx, ws, "lease", "interactive shell")
	if err != nil || cp == nil {
		t.Fatalf("dirty worktree: cp=%v err=%v", cp, err)
	}
	if cp.RunID != "lease" || cp.Summary != "interactive shell" {
		t.Fatalf("checkpoint = %+v", cp)
	}

	// Nothing changed since that checkpoint.
	again, err := mgr.CheckpointIfChanged(ctx, ws, "lease", "interactive shell")
	if err != nil || again != nil {
		t.Fatalf("unchanged since checkpoint: cp=%v err=%v", again, err)
	}
}

// Commands run inside a Reeve worktree (for example from `reeve worktree
// shell`) belong to the worktree's project, not a new one.
func TestEnsureProjectFromInsideAWorktreeFindsItsProject(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mgr := NewManager(st, t.TempDir())
	proj, mainWS, err := mgr.EnsureProject(ctx, initTestRepo(t), "claude")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := mgr.CreateWorktree(ctx, proj, "wt/inside")
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(ws.Path, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	got, gotMain, err := mgr.EnsureProject(ctx, sub, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != proj.ID || gotMain.ID != mainWS.ID {
		t.Fatalf("got project %s / main %s, want %s / %s", got.ID, gotMain.ID, proj.ID, mainWS.ID)
	}
	projects, _ := st.ListProjects(ctx)
	if len(projects) != 1 {
		t.Fatalf("a second project was registered: %d", len(projects))
	}
}
