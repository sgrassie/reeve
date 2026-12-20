package coordinator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
)

func TestSideQuestLinksToItsParentWithoutAWorktree(t *testing.T) {
	ctx := context.Background()
	coord, _, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	if _, err := coord.SwitchOrchestrator(ctx, sess.ID, "codex", "gpt-6.3-astra"); err != nil {
		t.Fatal(err)
	}

	child, ws, err := coord.ForkSession(ctx, sess.ID, ForkOptions{Title: "Look into flaky test"})
	if err != nil {
		t.Fatal(err)
	}
	if ws != nil {
		t.Fatalf("side quest got a worktree: %+v", ws)
	}
	if child.ParentSessionID != sess.ID || child.Title != "Look into flaky test" || child.ForkCheckpointID != "" {
		t.Fatalf("child = %+v", child)
	}
	// The child keeps the parent's orchestrator choice.
	if child.OrchestratorAgent != "codex" || child.OrchestratorModel != "gpt-6.3-astra" {
		t.Fatalf("orchestrator = %s/%s", child.OrchestratorAgent, child.OrchestratorModel)
	}
	if untitled, _, err := coord.ForkSession(ctx, sess.ID, ForkOptions{}); err != nil || !strings.HasPrefix(untitled.Title, "Side quest from ") {
		t.Fatalf("default title = %q, %v", untitled.Title, err)
	}
}

func TestForkFromACheckpointGetsItsOwnWorktreeAndBrief(t *testing.T) {
	ctx := context.Background()
	coord, proj, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	src, err := coord.git.CreateWorktree(ctx, proj, "wt/original")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src.Path, "plan.md"), []byte("first approach\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cp, err := coord.git.Checkpoint(ctx, src, "", "first approach")
	if err != nil {
		t.Fatal(err)
	}

	child, ws, err := coord.ForkSession(ctx, sess.ID, ForkOptions{CheckpointID: cp.ID})
	if err != nil {
		t.Fatal(err)
	}
	if ws == nil || ws.BaseCommit != cp.CommitSHA {
		t.Fatalf("worktree = %+v", ws)
	}
	if _, err := os.Stat(filepath.Join(ws.Path, "plan.md")); err != nil {
		t.Fatalf("fork lacks the checkpoint's files: %v", err)
	}
	if child.ParentSessionID != sess.ID || child.ForkCheckpointID != cp.ID || child.ForkWorkspaceID != ws.ID {
		t.Fatalf("child = %+v", child)
	}
	if !strings.HasPrefix(child.Title, "Fork of ") {
		t.Fatalf("title = %q", child.Title)
	}
	brief := coord.buildOrchestratorSystemBrief(ctx, child)
	for _, want := range []string{"Forked from", sess.Title, cp.ID, ws.Name, "reuse_worktree"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("brief lacks %q:\n%s", want, brief)
		}
	}
	if strings.Contains(coord.buildOrchestratorSystemBrief(ctx, sess), "Forked from") {
		t.Fatal("parent brief mentions a fork")
	}
}

func TestForkErrors(t *testing.T) {
	ctx := context.Background()
	coord, _, sess := newTestCoordinator(t, 4, adapter.NewMock("codex", "codex-sub", nil))
	if _, _, err := coord.ForkSession(ctx, "ses_missing", ForkOptions{}); err == nil {
		t.Fatal("missing session accepted")
	}
	if _, _, err := coord.ForkSession(ctx, sess.ID, ForkOptions{CheckpointID: "chk_missing"}); err == nil {
		t.Fatal("missing checkpoint accepted")
	}

	// A checkpoint from another project is refused.
	other, _, err := coord.CreateSession(ctx, initRepo(t), "other", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := coord.git.CreateWorktree(ctx, other, "wt/x")
	if err != nil {
		t.Fatal(err)
	}
	cp, err := coord.git.Checkpoint(ctx, ws, "", "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := coord.ForkSession(ctx, sess.ID, ForkOptions{CheckpointID: cp.ID}); err == nil {
		t.Fatal("checkpoint from another project accepted")
	}
}
