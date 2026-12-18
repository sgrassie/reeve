package gitwt

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/store"
)

func TestCompareCheckpoints(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mgr := NewManager(st, t.TempDir())
	proj, main, err := mgr.EnsureProject(ctx, initTestRepo(t), "claude")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := mgr.CreateWorktree(ctx, proj, "review")
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := func(ws *store.Workspace) string {
		t.Helper()
		cp, err := mgr.Checkpoint(ctx, ws, "", "comparison test")
		if err != nil {
			t.Fatal(err)
		}
		return cp.ID
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(ws.Path, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := runGit(ctx, ws.Path, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	write("README.md", "before first checkpoint\n")
	_, fallback, err := mgr.Diff(ctx, ws, "last_checkpoint")
	if err != nil || !strings.Contains(fallback, "-# demo\n+before first checkpoint") {
		t.Fatalf("expected base fallback before first checkpoint, patch=%q err=%v", fallback, err)
	}
	write("README.md", "# demo\n")
	from := checkpoint(ws)
	write("README.md", "checkpoint content\n")
	to := checkpoint(ws)
	write("README.md", "staged content\n")
	git("add", "README.md")
	write("README.md", "live content\n")
	write("latest.txt", "untracked live content\n")
	if err := mgr.EnsurePrivateExclude(ctx, ws.Path, "private.txt"); err != nil {
		t.Fatal(err)
	}
	write("private.txt", "ignored content\n")
	indexPath := strings.TrimSpace(git("rev-parse", "--path-format=absolute", "--git-path", "index"))
	before, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	head := git("rev-parse", "HEAD")
	objects := git("count-objects", "-v")

	stat, patch, err := mgr.CompareCheckpoints(ctx, ws, from, to)
	if err != nil || !strings.Contains(stat, "README.md") || !strings.Contains(patch, "+checkpoint content") || strings.Contains(patch, "live content") {
		t.Fatalf("historical comparison: stat=%q patch=%q err=%v", stat, patch, err)
	}
	stat, patch, err = mgr.CompareCheckpoints(ctx, ws, to, "")
	if err != nil || !strings.Contains(stat, "latest.txt") || !strings.Contains(patch, "-checkpoint content\n+live content") ||
		!strings.Contains(patch, "+untracked live content") || strings.Contains(patch, "staged content") || strings.Contains(patch, "private.txt") {
		t.Fatalf("live comparison: stat=%q patch=%q err=%v", stat, patch, err)
	}
	lastStat, lastPatch, err := mgr.Diff(ctx, ws, "last_checkpoint")
	if err != nil || lastStat != stat || lastPatch != patch {
		t.Fatalf("latest checkpoint diff: stat=%q patch=%q err=%v", lastStat, lastPatch, err)
	}
	_, basePatch, err := mgr.Diff(ctx, ws, "base")
	if err != nil || !strings.Contains(basePatch, "-# demo\n+live content") {
		t.Fatalf("base diff: patch=%q err=%v", basePatch, err)
	}
	after, err := os.ReadFile(indexPath)
	if err != nil || !bytes.Equal(before, after) || head != git("rev-parse", "HEAD") || objects != git("count-objects", "-v") {
		t.Fatalf("comparison changed repository state: %v", err)
	}
	other := checkpoint(main)
	for _, pair := range [][2]string{{other, to}, {from, other}, {"unknown", ""}, {"", to}} {
		if _, _, err := mgr.CompareCheckpoints(ctx, ws, pair[0], pair[1]); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("expected not found comparing %q to %q, got %v", pair[0], pair[1], err)
		}
	}
	write("oversize.txt", strings.Repeat("large diff line\n", maxDiffBytes))
	if _, patch, err := mgr.CompareCheckpoints(ctx, ws, to, ""); err != nil ||
		len(patch) > maxDiffBytes || !strings.HasSuffix(patch, "[diff truncated at 64KB]") {
		t.Fatalf("expected bounded patch, got %d bytes, err=%v", len(patch), err)
	}
}
