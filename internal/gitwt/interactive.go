package gitwt

import (
	"context"
	"fmt"
	"strings"

	"github.com/stuart/reeve/internal/store"
)

// CheckpointIfChanged checkpoints the worktree only when its files differ
// from the latest checkpoint, or from the worktree's base commit when there
// is none (not HEAD, which moves if the user commits by hand). It returns a
// nil checkpoint when nothing changed.
func (m *Manager) CheckpointIfChanged(ctx context.Context, ws *store.Workspace, runID, summary string) (*store.Checkpoint, error) {
	current, err := writeSnapshotTree(ctx, ws.Path)
	if err != nil {
		return nil, fmt.Errorf("snapshot worktree tree: %w", err)
	}
	base := "HEAD"
	if ws.BaseCommit != "" {
		base = ws.BaseCommit
	}
	if prev, err := m.store.LatestCheckpoint(ctx, ws.ID); err == nil && prev.CommitSHA != "" {
		base = prev.CommitSHA
	}
	baseTree, err := runGit(ctx, ws.Path, nil, "rev-parse", base+"^{tree}")
	if err != nil {
		return nil, fmt.Errorf("resolve %s tree: %w", base, err)
	}
	if strings.TrimSpace(baseTree) == current {
		return nil, nil
	}
	return m.Checkpoint(ctx, ws, runID, summary)
}
