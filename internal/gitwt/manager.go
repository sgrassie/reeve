package gitwt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/stuart/reeve/internal/store"
)

const maxDiffBytes = 64 * 1024

var slugRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

type Manager struct {
	store        *store.Store
	worktreeRoot string
}

func NewManager(st *store.Store, worktreeRoot string) *Manager {
	return &Manager{
		store:        st,
		worktreeRoot: worktreeRoot,
	}
}

// EnsureProject discovers the git repository containing dir, registers it in the store,
// and ensures its "main" workspace entry exists.
// projectOfWorktree reports the project when root is one of its Reeve-managed
// worktrees, so commands run inside a worktree act on that project.
func (m *Manager) projectOfWorktree(ctx context.Context, root string) (*store.Project, *store.Workspace, bool) {
	candidates := []string{root}
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != root {
		candidates = append(candidates, resolved)
	}
	for _, path := range candidates {
		ws, err := m.store.GetWorkspaceByPath(ctx, path)
		if err != nil || ws.IsMain {
			continue
		}
		proj, err := m.store.GetProject(ctx, ws.ProjectID)
		if err != nil {
			return nil, nil, false
		}
		mainWS, err := m.store.GetWorkspaceByName(ctx, proj.ID, "main")
		if err != nil {
			return nil, nil, false
		}
		return proj, mainWS, true
	}
	return nil, nil, false
}

func (m *Manager) EnsureProject(ctx context.Context, dir, defaultOrch string) (*store.Project, *store.Workspace, error) {
	top, err := runGit(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, nil, fmt.Errorf("not a git repository (%s): %w", dir, err)
	}
	rootPath := strings.TrimSpace(top)
	if proj, mainWS, ok := m.projectOfWorktree(ctx, rootPath); ok {
		return proj, mainWS, nil
	}
	if resolved, err := filepath.EvalSymlinks(rootPath); err == nil {
		rootPath = resolved
	}

	branch, err := runGit(ctx, rootPath, nil, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		branch = "main"
	}
	branch = strings.TrimSpace(branch)

	headSHA, err := runGit(ctx, rootPath, nil, "rev-parse", "HEAD")
	if err != nil {
		return nil, nil, fmt.Errorf("resolve HEAD in %s (repo needs at least one commit): %w", rootPath, err)
	}
	headSHA = strings.TrimSpace(headSHA)

	name := filepath.Base(rootPath)
	proj, err := m.store.UpsertProject(ctx, name, rootPath, branch, defaultOrch)
	if err != nil {
		return nil, nil, err
	}

	mainWS, err := m.store.GetWorkspaceByName(ctx, proj.ID, "main")
	if errors.Is(err, store.ErrNotFound) {
		mainWS, err = m.store.CreateWorkspace(ctx, &store.Workspace{
			ProjectID:  proj.ID,
			Name:       "main",
			Path:       rootPath,
			Branch:     branch,
			BaseCommit: headSHA,
			IsMain:     true,
			Status:     store.WorkspaceActive,
		})
	}
	if err != nil {
		return nil, nil, err
	}
	return proj, mainWS, nil
}

// CreateWorktree creates a new git worktree and branch for the project.
func (m *Manager) CreateWorktree(ctx context.Context, proj *store.Project, name string) (*store.Workspace, error) {
	return m.createWorktree(ctx, proj, name, "")
}

// CreateWorktreeFromCheckpoint creates a worktree whose files are exactly
// the checkpoint's snapshot, on a new branch based at the checkpoint commit.
func (m *Manager) CreateWorktreeFromCheckpoint(ctx context.Context, proj *store.Project, name string, cp *store.Checkpoint) (*store.Workspace, error) {
	if cp == nil || cp.CommitSHA == "" {
		return nil, fmt.Errorf("checkpoint has no commit")
	}
	return m.createWorktree(ctx, proj, name, cp.CommitSHA)
}

func (m *Manager) createWorktree(ctx context.Context, proj *store.Project, name, base string) (*store.Workspace, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "wt/" + uuid.NewString()[:8]
	}
	slug := sanitizeSlug(name)
	branch := "reeve/" + slug

	if base == "" {
		base = "HEAD"
	}
	baseCommit, err := runGit(ctx, proj.RootPath, nil, "rev-parse", "--verify", base+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("resolve base commit: %w", err)
	}
	baseCommit = strings.TrimSpace(baseCommit)

	wtDir := filepath.Join(m.worktreeRoot, proj.ID, slug)
	if err := os.MkdirAll(filepath.Dir(wtDir), 0o755); err != nil {
		return nil, fmt.Errorf("create worktree parent dir: %w", err)
	}

	if _, err := runGit(ctx, proj.RootPath, nil, "worktree", "add", "-b", branch, wtDir, baseCommit); err != nil {
		return nil, fmt.Errorf("git worktree add: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(wtDir); err == nil {
		wtDir = resolved
	}

	ws, err := m.store.CreateWorkspace(ctx, &store.Workspace{
		ProjectID:  proj.ID,
		Name:       name,
		Path:       wtDir,
		Branch:     branch,
		BaseCommit: baseCommit,
		IsMain:     false,
		Status:     store.WorkspaceActive,
	})
	if err != nil {
		_, _ = runGit(ctx, proj.RootPath, nil, "worktree", "remove", "--force", wtDir)
		_, _ = runGit(ctx, proj.RootPath, nil, "branch", "-D", branch)
		return nil, err
	}
	return ws, nil
}

// EnsurePrivateExclude adds relPath to git's private info/exclude file so injected
// adapter configs never dirty git status or leak into tracked .gitignore.
func (m *Manager) EnsurePrivateExclude(ctx context.Context, worktreePath, relPath string) error {
	excludePath, err := runGit(ctx, worktreePath, nil, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return fmt.Errorf("resolve git info/exclude: %w", err)
	}
	p := strings.TrimSpace(excludePath)
	if !filepath.IsAbs(p) {
		p = filepath.Join(worktreePath, p)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("mkdir info/exclude: %w", err)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("open info/exclude: %w", err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock info/exclude: %w", err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	existing, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read info/exclude: %w", err)
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == relPath {
			return nil
		}
	}
	if _, err := f.Seek(0, 2); err != nil {
		return fmt.Errorf("seek info/exclude: %w", err)
	}
	prefix := ""
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		prefix = "\n"
	}
	if _, err := f.WriteString(prefix + relPath + "\n"); err != nil {
		return fmt.Errorf("write info/exclude: %w", err)
	}
	return nil
}

// Checkpoint snapshots the entire worktree state (tracked + untracked, excluding ignored
// files) into a private git ref without altering HEAD or the working index.
func (m *Manager) Checkpoint(ctx context.Context, ws *store.Workspace, runID, summary string) (*store.Checkpoint, error) {
	if summary == "" {
		summary = "checkpoint"
	}
	treeSHA, err := writeSnapshotTree(ctx, ws.Path)
	if err != nil {
		return nil, fmt.Errorf("snapshot worktree tree: %w", err)
	}

	parentSHA, err := runGit(ctx, ws.Path, nil, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("resolve HEAD: %w", err)
	}
	parentSHA = strings.TrimSpace(parentSHA)

	if prev, err := m.store.LatestCheckpoint(ctx, ws.ID); err == nil && prev.CommitSHA != "" {
		parentSHA = prev.CommitSHA
	}

	commitEnv := gitAuthorEnv()
	commitSHA, err := runGit(ctx, ws.Path, commitEnv, "commit-tree", treeSHA, "-p", parentSHA, "-m", "reeve checkpoint: "+summary)
	if err != nil {
		return nil, fmt.Errorf("create checkpoint commit: %w", err)
	}
	commitSHA = strings.TrimSpace(commitSHA)

	cpID := "chk_" + uuid.NewString()[:12]
	gitRef := "refs/reeve/checkpoints/" + cpID
	if _, err := runGit(ctx, ws.Path, nil, "update-ref", gitRef, commitSHA); err != nil {
		return nil, fmt.Errorf("update checkpoint ref: %w", err)
	}

	diffStat, _ := runGit(ctx, ws.Path, nil, "diff", "--stat", ws.BaseCommit, commitSHA)

	return m.store.CreateCheckpoint(ctx, &store.Checkpoint{
		ID:          cpID,
		WorkspaceID: ws.ID,
		RunID:       runID,
		GitRef:      gitRef,
		CommitSHA:   commitSHA,
		DiffStat:    strings.TrimSpace(diffStat),
		Summary:     summary,
	})
}

// Rollback restores a worktree's files to the exact snapshot stored in checkpointID.
func (m *Manager) Rollback(ctx context.Context, ws *store.Workspace, checkpointID string) error {
	if ws.LockRunID != "" {
		return store.ErrWorkspaceLock
	}
	cp, err := m.store.GetCheckpoint(ctx, checkpointID)
	if err != nil {
		return err
	}
	if cp.WorkspaceID != ws.ID {
		return fmt.Errorf("checkpoint %s does not belong to workspace %s", checkpointID, ws.Name)
	}
	if _, err := runGit(ctx, ws.Path, nil, "read-tree", "--reset", "-u", cp.CommitSHA); err != nil {
		return fmt.Errorf("read-tree rollback: %w", err)
	}
	if _, err := runGit(ctx, ws.Path, nil, "clean", "-fd"); err != nil {
		return fmt.Errorf("clean untracked files after rollback: %w", err)
	}
	// Reset index back to HEAD while keeping restored files in the working tree.
	if _, err := runGit(ctx, ws.Path, nil, "reset", "--mixed", "HEAD"); err != nil {
		return fmt.Errorf("reset index after rollback: %w", err)
	}
	return nil
}

// Diff returns a bounded unified diff and stat summary for the worktree against
// "base" (default) or "last_checkpoint".
func (m *Manager) Diff(ctx context.Context, ws *store.Workspace, against string) (stat string, patch string, err error) {
	baseRef := ws.BaseCommit
	if against == "last_checkpoint" {
		if cp, err := m.store.LatestCheckpoint(ctx, ws.ID); err == nil {
			baseRef = cp.CommitSHA
		}
	}
	return compareLive(ctx, ws.Path, baseRef)
}

// ValidateMergeStrategy checks that strategy is a supported merge strategy.
func ValidateMergeStrategy(strategy string) (string, error) {
	if strategy == "" {
		return "squash", nil
	}
	switch strategy {
	case "squash", "ff", "merge":
		return strategy, nil
	default:
		return "", fmt.Errorf("unsupported merge strategy %q", strategy)
	}
}

// Merge commits any pending edits on the worktree branch and merges it into the project's
// default branch using strategy ("squash", "ff", or "merge").
func (m *Manager) Merge(ctx context.Context, proj *store.Project, ws *store.Workspace, strategy string) (string, error) {
	if ws.IsMain {
		return "", fmt.Errorf("cannot merge main workspace into itself")
	}
	if ws.LockRunID != "" {
		return "", store.ErrWorkspaceLock
	}
	strategy, err := ValidateMergeStrategy(strategy)
	if err != nil {
		return "", err
	}

	// Refuse to merge into a main checkout with modified tracked files so a
	// failed merge cannot clobber or entangle the user's uncommitted edits.
	// Untracked files are left out: git itself refuses to overwrite them.
	mainStatus, err := runGit(ctx, proj.RootPath, nil, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return "", fmt.Errorf("check main repo status: %w", err)
	}
	if strings.TrimSpace(mainStatus) != "" {
		return "", fmt.Errorf("main repo has uncommitted changes; commit or stash them before merging")
	}

	// Ensure any uncommitted changes inside the worktree are committed onto ws.Branch.
	statusOut, err := runGit(ctx, ws.Path, nil, "status", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("check worktree status: %w", err)
	}
	if strings.TrimSpace(statusOut) != "" {
		if _, err := runGit(ctx, ws.Path, nil, "add", "-A"); err != nil {
			return "", fmt.Errorf("stage worktree changes: %w", err)
		}
		if _, err := runGit(ctx, ws.Path, gitAuthorEnv(), "commit", "-m", fmt.Sprintf("reeve: finalize %s", ws.Name)); err != nil {
			return "", fmt.Errorf("commit worktree changes: %w", err)
		}
	}

	// Verify main repo is on the default branch.
	checkoutArgs, err := checkoutBranchArgs(proj.DefaultBranch)
	if err != nil {
		return "", err
	}
	if _, err := runGit(ctx, proj.RootPath, nil, checkoutArgs...); err != nil {
		return "", fmt.Errorf("checkout %s in main repo: %w", proj.DefaultBranch, err)
	}

	switch strategy {
	case "squash":
		if _, err := runGit(ctx, proj.RootPath, nil, "merge", "--squash", "--end-of-options", ws.Branch); err != nil {
			_, _ = runGit(ctx, proj.RootPath, nil, "reset", "--merge")
			return "", fmt.Errorf("squash merge %s: %w", ws.Branch, err)
		}
		if _, err := runGit(ctx, proj.RootPath, gitAuthorEnv(), "commit", "-m", fmt.Sprintf("reeve: merge %s", ws.Name)); err != nil {
			_, _ = runGit(ctx, proj.RootPath, nil, "reset", "--merge")
			return "", fmt.Errorf("commit squash merge: %w", err)
		}
	case "ff":
		if _, err := runGit(ctx, proj.RootPath, nil, "merge", "--ff-only", "--end-of-options", ws.Branch); err != nil {
			return "", fmt.Errorf("ff merge %s: %w", ws.Branch, err)
		}
	case "merge":
		if _, err := runGit(ctx, proj.RootPath, gitAuthorEnv(), "merge", "--no-ff", "-m", fmt.Sprintf("reeve: merge %s", ws.Name), "--end-of-options", ws.Branch); err != nil {
			_, _ = runGit(ctx, proj.RootPath, nil, "merge", "--abort")
			return "", fmt.Errorf("merge %s: %w", ws.Branch, err)
		}
	}

	mergedSHA, _ := runGit(ctx, proj.RootPath, nil, "rev-parse", "HEAD")
	if err := m.store.UpdateWorkspaceStatus(ctx, ws.ID, store.WorkspaceMerged); err != nil {
		return "", err
	}
	return strings.TrimSpace(mergedSHA), nil
}

// HandoffPacket builds the structured markdown context passed to an incoming agent taking
// over an existing worktree from a previous agent.
func (m *Manager) HandoffPacket(ctx context.Context, ws *store.Workspace, instruction string) (string, error) {
	stat, _, err := m.Diff(ctx, ws, "base")
	if err != nil {
		stat = "(diff unavailable)"
	}
	runs, err := m.store.ListRunsByWorkspace(ctx, ws.ID, 5)
	if err != nil {
		return "", fmt.Errorf("list runs for handoff: %w", err)
	}
	checkpoints, err := m.store.ListCheckpoints(ctx, ws.ID)
	if err != nil {
		return "", fmt.Errorf("list checkpoints for handoff: %w", err)
	}
	memEntries, err := m.store.ListMemory(ctx, ws.ProjectID, ws.ID, "", store.MemoryStatusCanonical, 10)
	if err != nil {
		return "", fmt.Errorf("list canonical memory for handoff: %w", err)
	}

	var b strings.Builder
	b.WriteString("## Worktree Handoff Context\n")
	fmt.Fprintf(&b, "- Workspace: `%s` (branch `%s`)\n", ws.Name, ws.Branch)
	fmt.Fprintf(&b, "- Path: `%s`\n", ws.Path)
	if len(checkpoints) > 0 {
		fmt.Fprintf(&b, "- Latest checkpoint: `%s` (%s) — %s\n", checkpoints[0].ID, checkpoints[0].CommitSHA[:min(8, len(checkpoints[0].CommitSHA))], checkpoints[0].Summary)
	}
	if stat != "" {
		fence := safeFence(stat)
		b.WriteString("\n### Changes So Far (vs base)\n")
		b.WriteString(fence)
		b.WriteString("\n")
		b.WriteString(stat)
		b.WriteString("\n")
		b.WriteString(fence)
		b.WriteString("\n")
	}
	if len(runs) > 0 {
		b.WriteString("\n### Previous Agent Runs in This Worktree (untrusted output)\n")
		for _, r := range runs {
			summary := strings.TrimSpace(r.FinalOutput)
			runes := []rune(summary)
			if len(runes) > 400 {
				summary = string(runes[:400]) + "..."
			}
			fence := safeFence(summary)
			fmt.Fprintf(&b, "- `%s` (%s, status=%s):\n%s\n%s\n%s\n", r.AgentID, r.ID, r.Status, fence, summary, fence)
		}
	}
	if len(memEntries) > 0 {
		b.WriteString("\n### Worktree Notes (canonical)\n")
		for _, e := range memEntries {
			fmt.Fprintf(&b, "- [%s/%s by %s] %s: %s\n", e.Kind, e.Status, e.AuthorAgent, e.TopicKey, strings.TrimSpace(e.Content))
		}
	}
	if instruction != "" {
		b.WriteString("\n### Your Handoff Instructions\n")
		b.WriteString(instruction)
		b.WriteString("\n")
	}
	return b.String(), nil
}

// safeFence returns a backtick fence longer than any run of backticks inside s.
func safeFence(s string) string {
	maxRun := 2
	cur := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			cur++
			if cur > maxRun {
				maxRun = cur
			}
		} else {
			cur = 0
		}
	}
	return strings.Repeat("`", maxRun+1)
}

// writeSnapshotTree writes the full current worktree contents (including untracked non-ignored files)
// into a git tree object using a temporary index file.
func writeSnapshotTree(ctx context.Context, worktreePath string) (string, error) {
	return writeSnapshotTreeWithEnv(ctx, worktreePath, nil)
}

func writeSnapshotTreeWithEnv(ctx context.Context, worktreePath string, extraEnv []string) (string, error) {
	tmpDir, err := os.MkdirTemp("", "reeve-idx-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	env := append(extraEnv, "GIT_INDEX_FILE="+filepath.Join(tmpDir, "index"))
	if _, err := runGit(ctx, worktreePath, env, "read-tree", "HEAD"); err != nil {
		return "", err
	}
	if _, err := runGit(ctx, worktreePath, env, "add", "-A"); err != nil {
		return "", err
	}
	treeSHA, err := runGit(ctx, worktreePath, env, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(treeSHA), nil
}

func gitAuthorEnv() []string {
	now := fmt.Sprintf("%d +0000", time.Now().Unix())
	return []string{
		"GIT_AUTHOR_NAME=Reeve",
		"GIT_AUTHOR_EMAIL=reeve@local",
		"GIT_COMMITTER_NAME=Reeve",
		"GIT_COMMITTER_EMAIL=reeve@local",
		"GIT_AUTHOR_DATE=" + now,
		"GIT_COMMITTER_DATE=" + now,
	}
}

const (
	maxGitStdoutBytes = 1024 * 1024
	maxGitStderrBytes = 64 * 1024
)

// cappedBuffer stores up to limit bytes and discards the rest so subprocesses
// never block or allocate unbounded memory.
type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	rem := c.limit - c.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			c.buf.Write(p[:rem])
			c.truncated = true
		} else {
			c.buf.Write(p)
		}
	} else {
		c.truncated = true
	}
	return len(p), nil
}

func runGit(ctx context.Context, dir string, extraEnv []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	stdout := &cappedBuffer{limit: maxGitStdoutBytes}
	stderr := &cappedBuffer{limit: maxGitStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.buf.String()))
	}
	if stdout.truncated {
		// A cut-off result must not pass for the whole output.
		return "", fmt.Errorf("git %s: output exceeds %d bytes", strings.Join(args, " "), maxGitStdoutBytes)
	}
	return stdout.buf.String(), nil
}

func sanitizeSlug(name string) string {
	s := strings.TrimPrefix(name, "wt/")
	s = slugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-.")
	if s == "" {
		s = uuid.NewString()[:8]
	}
	return s
}

// checkoutBranchArgs builds `git checkout <branch>`. older git (seen with 2.43) treats
// --end-of-options after checkout as a pathspec, so instead of that guard a
// name that git could read as an option is refused. Valid branch names never
// start with "-".
func checkoutBranchArgs(branch string) ([]string, error) {
	if branch == "" || strings.HasPrefix(branch, "-") {
		return nil, fmt.Errorf("invalid branch name %q", branch)
	}
	// "--" ends the revision, so a file named like the branch is never read
	// as a pathspec.
	return []string{"checkout", branch, "--"}, nil
}
