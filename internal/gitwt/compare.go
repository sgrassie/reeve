package gitwt

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/stuart/reeve/internal/store"
)

// CompareCheckpoints reports changes from a workspace checkpoint to another
// checkpoint in that workspace, or to the live files when toCheckpointID is empty.
func (m *Manager) CompareCheckpoints(ctx context.Context, ws *store.Workspace, fromCheckpointID, toCheckpointID string) (stat string, patch string, err error) {
	from, err := m.checkpointCommit(ctx, ws.ID, fromCheckpointID)
	if err != nil {
		return "", "", err
	}

	if toCheckpointID == "" {
		return compareLive(ctx, ws.Path, from)
	}
	to, err := m.checkpointCommit(ctx, ws.ID, toCheckpointID)
	if err != nil {
		return "", "", err
	}
	return compareTrees(ctx, ws.Path, nil, from, to)
}

func compareLive(ctx context.Context, path, from string) (string, string, error) {
	objects, err := runGit(ctx, path, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return "", "", fmt.Errorf("locate worktree objects: %w", err)
	}
	objects = strings.TrimSuffix(objects, "\n")
	tmpObjects, err := os.MkdirTemp("", "reeve-objects-*")
	if err != nil {
		return "", "", fmt.Errorf("create temporary object directory: %w", err)
	}
	defer os.RemoveAll(tmpObjects)
	info := filepath.Join(tmpObjects, "info")
	if err := os.Mkdir(info, 0o700); err != nil {
		return "", "", fmt.Errorf("create temporary object metadata directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(info, "alternates"), []byte(objects+"\n"), 0o600); err != nil {
		return "", "", fmt.Errorf("link existing repository objects: %w", err)
	}
	env := []string{"GIT_OBJECT_DIRECTORY=" + tmpObjects, "GIT_OPTIONAL_LOCKS=0"}
	to, err := writeSnapshotTreeWithEnv(ctx, path, env)
	if err != nil {
		return "", "", fmt.Errorf("snapshot live worktree: %w", err)
	}
	return compareTrees(ctx, path, env, from, to)
}

func compareTrees(ctx context.Context, path string, env []string, from, to string) (stat, patch string, err error) {
	stat, err = boundedGitDiff(ctx, path, env, "--stat", from, to)
	if err != nil {
		return "", "", err
	}
	patch, err = boundedGitDiff(ctx, path, env, "--patch", from, to)
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(stat), patch, nil
}

func (m *Manager) checkpointCommit(ctx context.Context, workspaceID, checkpointID string) (string, error) {
	checkpoint, err := m.store.GetCheckpoint(ctx, checkpointID)
	if err != nil {
		return "", err
	}
	if checkpoint.WorkspaceID != workspaceID {
		return "", fmt.Errorf("checkpoint %q in workspace %q: %w", checkpointID, workspaceID, store.ErrNotFound)
	}
	return checkpoint.CommitSHA, nil
}

func boundedGitDiff(ctx context.Context, dir string, env []string, format, from, to string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "diff", format, "--no-ext-diff", "--no-textconv", "--no-color", "--end-of-options", from, to, "--")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr diffBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git diff %s: %w (%s)", format, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

type diffBuffer struct {
	buf       bytes.Buffer
	truncated bool
}

func (b *diffBuffer) Write(p []byte) (int, error) {
	n := min(len(p), maxDiffBytes-b.buf.Len())
	b.buf.Write(p[:n])
	b.truncated = b.truncated || n < len(p)
	return len(p), nil
}

func (b *diffBuffer) String() string {
	if !b.truncated {
		return b.buf.String()
	}
	const marker = "\n... [diff truncated at 64KB]"
	return strings.ToValidUTF8(string(b.buf.Bytes()[:maxDiffBytes-len(marker)]), "") + marker
}
