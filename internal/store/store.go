package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

const timeFormat = "2006-01-02T15:04:05.000000000Z"

type Store struct {
	db *sql.DB

	observerMu     sync.RWMutex
	memoryObserver func(projectID string)
}

// SetMemoryObserver registers fn to be called with the project ID after each
// successful memory write or status change. Pass nil to stop observing.
func (s *Store) SetMemoryObserver(fn func(projectID string)) {
	s.observerMu.Lock()
	defer s.observerMu.Unlock()
	s.memoryObserver = fn
}

func (s *Store) notifyMemory(projectID string) {
	s.observerMu.RLock()
	fn := s.memoryObserver
	s.observerMu.RUnlock()
	if fn != nil {
		fn(projectID)
	}
}

func sqliteDSN(path string) string {
	if path == ":memory:" {
		return ":memory:?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	}
	// A relative path would be rendered as file://dir/name, which SQLite reads
	// as a URI authority and rejects.
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	u := url.URL{
		Scheme:   "file",
		Path:     path,
		RawQuery: "_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)",
	}
	return u.String()
}

func Open(path string) (*Store, error) {
	if path != ":memory:" {
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create db directory: %w", err)
		}
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open db file %s: %w", path, err)
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("stat db file %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			_ = f.Close()
			return nil, fmt.Errorf("db path %s is not a regular file", path)
		}
		if info.Mode().Perm()&0o077 != 0 {
			_ = f.Chmod(0o600)
		}
		_ = f.Close()
	}
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	// Serialise connections inside this process to avoid SQLITE_BUSY under concurrent goroutines.
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping sqlite %s: %w", path, err)
	}

	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	migrations := []struct {
		version int
		ddl     string
	}{
		{1, schemaV1},
		{2, schemaV2},
		{3, schemaV3},
		{4, schemaV4},
		{5, schemaV5},
		{6, schemaV6},
		{7, schemaV7},
		{8, schemaV8},
		{9, schemaV9},
		{10, schemaV10},
		{11, schemaV11},
		{12, schemaV12},
		{13, schemaV13},
		{14, schemaV14},
	}
	for _, m := range migrations {
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, m.version).Scan(&count); err != nil {
			return fmt.Errorf("check migration v%d: %w", m.version, err)
		}
		if count > 0 {
			continue
		}
		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("begin migration v%d: %w", m.version, err)
		}
		ddl := m.ddl
		if m.version == 5 {
			// Two branches each shipped a v4. A database that took the
			// escalated_at v4 already has the column but not the indexes.
			var have int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('runs') WHERE name = 'escalated_at'`).Scan(&have); err != nil {
				tx.Rollback()
				return fmt.Errorf("check schema v%d: %w", m.version, err)
			}
			if have > 0 {
				ddl = schemaV4
			}
		}
		if _, err := tx.Exec(ddl); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply schema v%d: %w", m.version, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, m.version, formatTime(time.Now().UTC())); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration v%d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration v%d: %w", m.version, err)
		}
	}
	return nil
}

func formatTime(t time.Time) string {
	return t.UTC().Format(timeFormat)
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t, _ = time.Parse(time.RFC3339, s)
	}
	return t
}

func newID(prefix string) string {
	id := uuid.New()
	return fmt.Sprintf("%s_%x", prefix, id[:6])
}

// --- Settings ---

func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("get setting %q: %w", key, err)
	}
	return value, nil
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, formatTime(time.Now().UTC()),
	)
	if err != nil {
		return fmt.Errorf("set setting %q: %w", key, err)
	}
	return nil
}

func (s *Store) GetLastActiveProjectID(ctx context.Context) (string, error) {
	id, err := s.GetSetting(ctx, SettingLastActiveProjectID)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	return id, err
}

func (s *Store) SetLastActiveProjectID(ctx context.Context, projectID string) error {
	return s.SetSetting(ctx, SettingLastActiveProjectID, projectID)
}

// --- Projects ---

func (s *Store) UpsertProject(ctx context.Context, name, rootPath, defaultBranch, defaultOrch string) (*Project, error) {
	if existing, err := s.GetProjectByPath(ctx, rootPath); err == nil {
		return existing, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	p := &Project{
		ID:                  newID("proj"),
		Name:                name,
		RootPath:            rootPath,
		DefaultBranch:       defaultBranch,
		DefaultOrchestrator: defaultOrch,
		CreatedAt:           time.Now().UTC(),
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO projects (id, name, root_path, default_branch, default_orchestrator, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.RootPath, p.DefaultBranch, p.DefaultOrchestrator, formatTime(p.CreatedAt),
	)
	if err != nil {
		return nil, fmt.Errorf("insert project: %w", err)
	}
	return p, nil
}

func (s *Store) GetProject(ctx context.Context, id string) (*Project, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, name, root_path, default_branch, default_orchestrator, watch_prs, paused, created_at FROM projects WHERE id = ?`, id)
	return scanProject(row)
}

func (s *Store) GetProjectByPath(ctx context.Context, rootPath string) (*Project, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, name, root_path, default_branch, default_orchestrator, watch_prs, paused, created_at FROM projects WHERE root_path = ?`, rootPath)
	return scanProject(row)
}

func (s *Store) ListProjects(ctx context.Context) ([]*Project, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, root_path, default_branch, default_orchestrator, watch_prs, paused, created_at FROM projects ORDER BY created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()
	var out []*Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanProject(r scanner) (*Project, error) {
	var p Project
	var created string
	if err := r.Scan(&p.ID, &p.Name, &p.RootPath, &p.DefaultBranch, &p.DefaultOrchestrator, &p.WatchPRs, &p.Paused, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan project: %w", err)
	}
	p.CreatedAt = parseTime(created)
	return &p, nil
}

// --- Workspaces ---

func (s *Store) CreateWorkspace(ctx context.Context, w *Workspace) (*Workspace, error) {
	if w.ID == "" {
		w.ID = newID("ws")
	}
	if w.Status == "" {
		w.Status = WorkspaceActive
	}
	if w.CreatedAt.IsZero() {
		w.CreatedAt = time.Now().UTC()
	}
	isMain := 0
	if w.IsMain {
		isMain = 1
	}
	var lock sql.NullString
	if w.LockRunID != "" {
		lock = sql.NullString{String: w.LockRunID, Valid: true}
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO workspaces (id, project_id, name, path, branch, base_commit, is_main, lock_run_id, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ID, w.ProjectID, w.Name, w.Path, w.Branch, w.BaseCommit, isMain, lock, w.Status, formatTime(w.CreatedAt),
	)
	if err != nil {
		return nil, fmt.Errorf("insert workspace: %w", err)
	}
	return w, nil
}

func (s *Store) GetWorkspace(ctx context.Context, id string) (*Workspace, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, project_id, name, path, branch, base_commit, is_main, lock_run_id, status, created_at FROM workspaces WHERE id = ?`, id)
	return scanWorkspace(row)
}

func (s *Store) GetWorkspaceByName(ctx context.Context, projectID, name string) (*Workspace, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, project_id, name, path, branch, base_commit, is_main, lock_run_id, status, created_at
		 FROM workspaces WHERE project_id = ? AND name = ?`, projectID, name)
	return scanWorkspace(row)
}

// GetWorkspaceByPath finds the workspace whose root is path.
func (s *Store) GetWorkspaceByPath(ctx context.Context, path string) (*Workspace, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, project_id, name, path, branch, base_commit, is_main, lock_run_id, status, created_at
		 FROM workspaces WHERE path = ?`, path)
	return scanWorkspace(row)
}

func (s *Store) ListWorkspaces(ctx context.Context, projectID string) ([]*Workspace, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, project_id, name, path, branch, base_commit, is_main, lock_run_id, status, created_at
		 FROM workspaces WHERE project_id = ? ORDER BY is_main DESC, created_at DESC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}
	defer rows.Close()
	var out []*Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// AcquireWorkspaceLock atomically claims the write lock on a workspace for runID.
func (s *Store) AcquireWorkspaceLock(ctx context.Context, workspaceID, runID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE workspaces SET lock_run_id = ? WHERE id = ? AND (lock_run_id IS NULL OR lock_run_id = '' OR lock_run_id = ?)`,
		runID, workspaceID, runID,
	)
	if err != nil {
		return fmt.Errorf("acquire workspace lock: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("acquire workspace lock rows: %w", err)
	}
	if n == 0 {
		// Check whether workspace exists vs locked.
		if _, err := s.GetWorkspace(ctx, workspaceID); err != nil {
			if errors.Is(err, ErrNotFound) {
				return ErrNotFound
			}
			return fmt.Errorf("check workspace %q: %w", workspaceID, err)
		}
		return ErrWorkspaceLock
	}
	return nil
}

func (s *Store) ReleaseWorkspaceLock(ctx context.Context, workspaceID, runID string) error {
	if runID == "" {
		return fmt.Errorf("release workspace lock: empty runID (use ForceReleaseWorkspaceLock for recovery)")
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE workspaces SET lock_run_id = NULL WHERE id = ? AND lock_run_id = ?`,
		workspaceID, runID,
	)
	if err != nil {
		return fmt.Errorf("release workspace lock: %w", err)
	}
	return nil
}

// ForceReleaseWorkspaceLock unconditionally clears a workspace lock during
// crash recovery. Normal run paths must use ReleaseWorkspaceLock.
func (s *Store) ForceReleaseWorkspaceLock(ctx context.Context, workspaceID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE workspaces SET lock_run_id = NULL WHERE id = ?`,
		workspaceID,
	)
	if err != nil {
		return fmt.Errorf("force release workspace lock: %w", err)
	}
	return nil
}

func (s *Store) UpdateWorkspaceStatus(ctx context.Context, workspaceID, status string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE workspaces SET status = ? WHERE id = ?`, status, workspaceID)
	if err != nil {
		return fmt.Errorf("update workspace status: %w", err)
	}
	return nil
}

func scanWorkspace(r scanner) (*Workspace, error) {
	var w Workspace
	var isMain int
	var lock sql.NullString
	var created string
	if err := r.Scan(&w.ID, &w.ProjectID, &w.Name, &w.Path, &w.Branch, &w.BaseCommit, &isMain, &lock, &w.Status, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan workspace: %w", err)
	}
	w.IsMain = isMain != 0
	w.LockRunID = lock.String
	w.CreatedAt = parseTime(created)
	return &w, nil
}

// --- Checkpoints ---

func (s *Store) CreateCheckpoint(ctx context.Context, cp *Checkpoint) (*Checkpoint, error) {
	if cp.ID == "" {
		cp.ID = newID("chk")
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	var runID sql.NullString
	if cp.RunID != "" {
		runID = sql.NullString{String: cp.RunID, Valid: true}
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO checkpoints (id, workspace_id, run_id, git_ref, commit_sha, diff_stat, summary, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		cp.ID, cp.WorkspaceID, runID, cp.GitRef, cp.CommitSHA, cp.DiffStat, cp.Summary, formatTime(cp.CreatedAt),
	)
	if err != nil {
		return nil, fmt.Errorf("insert checkpoint: %w", err)
	}
	return cp, nil
}

func (s *Store) GetCheckpoint(ctx context.Context, id string) (*Checkpoint, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, workspace_id, run_id, git_ref, commit_sha, diff_stat, summary, created_at FROM checkpoints WHERE id = ?`, id)
	return scanCheckpoint(row)
}

func (s *Store) ListCheckpoints(ctx context.Context, workspaceID string) ([]*Checkpoint, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, workspace_id, run_id, git_ref, commit_sha, diff_stat, summary, created_at
		 FROM checkpoints WHERE workspace_id = ? ORDER BY created_at DESC`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list checkpoints: %w", err)
	}
	defer rows.Close()
	var out []*Checkpoint
	for rows.Next() {
		cp, err := scanCheckpoint(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cp)
	}
	return out, rows.Err()
}

func (s *Store) LatestCheckpoint(ctx context.Context, workspaceID string) (*Checkpoint, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, workspace_id, run_id, git_ref, commit_sha, diff_stat, summary, created_at
		 FROM checkpoints WHERE workspace_id = ? ORDER BY created_at DESC LIMIT 1`, workspaceID)
	return scanCheckpoint(row)
}

func scanCheckpoint(r scanner) (*Checkpoint, error) {
	var cp Checkpoint
	var runID sql.NullString
	var created string
	if err := r.Scan(&cp.ID, &cp.WorkspaceID, &runID, &cp.GitRef, &cp.CommitSHA, &cp.DiffStat, &cp.Summary, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan checkpoint: %w", err)
	}
	cp.RunID = runID.String
	cp.CreatedAt = parseTime(created)
	return &cp, nil
}

// --- Sessions ---

func (s *Store) CreateSession(ctx context.Context, projectID, title, orchAgent, orchModel string) (*Session, error) {
	now := time.Now().UTC()
	sess := &Session{
		ID:                newID("sess"),
		ProjectID:         projectID,
		Title:             title,
		OrchestratorAgent: orchAgent,
		OrchestratorModel: orchModel,
		Status:            SessionIdle,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (id, project_id, title, orchestrator_agent, orchestrator_model, orchestrator_ext_id, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, '', ?, ?, ?)`,
		sess.ID, sess.ProjectID, sess.Title, sess.OrchestratorAgent, sess.OrchestratorModel, sess.Status, formatTime(now), formatTime(now),
	)
	if err != nil {
		return nil, fmt.Errorf("insert session: %w", err)
	}
	return sess, nil
}

func (s *Store) GetSession(ctx context.Context, id string) (*Session, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, project_id, title, orchestrator_agent, orchestrator_model, orchestrator_ext_id, status, resolved, parent_session_id, fork_checkpoint_id, fork_workspace_id, kind, snoozed_until, created_at, updated_at
		 FROM sessions WHERE id = ?`, id)
	return scanSession(row)
}

func (s *Store) ListSessions(ctx context.Context, projectID string) ([]*Session, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, project_id, title, orchestrator_agent, orchestrator_model, orchestrator_ext_id, status, resolved, parent_session_id, fork_checkpoint_id, fork_workspace_id, kind, snoozed_until, created_at, updated_at
		 FROM sessions WHERE project_id = ? ORDER BY updated_at DESC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// UpdateSessionOrchestrator retains the native session only when requested and
// the adapter stays the same.
func (s *Store) UpdateSessionOrchestrator(ctx context.Context, sessionID, agent, model string, keepResume bool) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET orchestrator_agent = ?, orchestrator_model = ?,
		 orchestrator_ext_id = CASE WHEN ? AND orchestrator_agent = ? THEN orchestrator_ext_id ELSE '' END,
		 updated_at = ? WHERE id = ?`,
		agent, model, keepResume, agent, formatTime(time.Now().UTC()), sessionID,
	)
	if err != nil {
		return fmt.Errorf("update session orchestrator: %w", err)
	}
	return nil
}

func (s *Store) UpdateSessionState(ctx context.Context, sessionID, status, extID string) error {
	if extID != "" {
		_, err := s.db.ExecContext(ctx,
			`UPDATE sessions SET status = ?, orchestrator_ext_id = ?, updated_at = ? WHERE id = ?`,
			status, extID, formatTime(time.Now().UTC()), sessionID,
		)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET status = ?, updated_at = ? WHERE id = ?`,
		status, formatTime(time.Now().UTC()), sessionID,
	)
	return err
}

// SetSessionOrigin records where a fork or side quest came from.
// SetSessionSnooze hides a session from attention until the time, or clears
// the snooze when until is nil.
func (s *Store) SetSessionSnooze(ctx context.Context, sessionID string, until *time.Time) error {
	value := ""
	if until != nil {
		value = formatTime(until.UTC())
	}
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET snoozed_until = ? WHERE id = ?`, value, sessionID)
	if err != nil {
		return fmt.Errorf("set session snooze: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetProjectPaused pauses or resumes a project.
func (s *Store) SetProjectPaused(ctx context.Context, projectID string, paused bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE projects SET paused = ? WHERE id = ?`, paused, projectID)
	if err != nil {
		return fmt.Errorf("set project paused: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SetSessionOrigin(ctx context.Context, sessionID, parentID, checkpointID, workspaceID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET parent_session_id = ?, fork_checkpoint_id = ?, fork_workspace_id = ? WHERE id = ?`,
		parentID, checkpointID, workspaceID, sessionID)
	if err != nil {
		return fmt.Errorf("set session origin: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetSessionResolved marks a session resolved, or reopens it. It leaves
// updated_at alone so resolving does not reorder the session list.
func (s *Store) SetSessionResolved(ctx context.Context, sessionID string, resolved bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET resolved = ? WHERE id = ?`, resolved, sessionID)
	if err != nil {
		return fmt.Errorf("set session resolved: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("set session resolved: %w", err)
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanSession(r scanner) (*Session, error) {
	var sess Session
	var created, updated, snoozed string
	if err := r.Scan(&sess.ID, &sess.ProjectID, &sess.Title, &sess.OrchestratorAgent, &sess.OrchestratorModel, &sess.OrchestratorExtID, &sess.Status, &sess.Resolved, &sess.ParentSessionID, &sess.ForkCheckpointID, &sess.ForkWorkspaceID, &sess.Kind, &snoozed, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan session: %w", err)
	}
	sess.CreatedAt = parseTime(created)
	sess.UpdatedAt = parseTime(updated)
	if snoozed != "" {
		t := parseTime(snoozed)
		sess.SnoozedUntil = &t
	}
	return &sess, nil
}

// --- Runs & Events ---

func (s *Store) CreateRun(ctx context.Context, r *Run) (*Run, error) {
	if r.ID == "" {
		r.ID = newID("run")
	}
	if r.Status == "" {
		r.Status = RunQueued
	}
	if r.StartedAt.IsZero() {
		r.StartedAt = time.Now().UTC()
	}
	var parent sql.NullString
	if r.ParentRunID != "" {
		parent = sql.NullString{String: r.ParentRunID, Valid: true}
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO runs (id, session_id, workspace_id, parent_run_id, agent_id, model, role, safety_tier, external_id, status, prompt, final_output, error_text, started_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.SessionID, r.WorkspaceID, parent, r.AgentID, r.Model, r.Role, r.SafetyTier, r.ExternalID, r.Status, r.Prompt, r.FinalOutput, r.ErrorText, formatTime(r.StartedAt),
	)
	if err != nil {
		return nil, fmt.Errorf("insert run: %w", err)
	}
	return r, nil
}

// SetRunModelIfEmpty records the model a CLI reported for a run started
// without an explicit model. A model the user or orchestrator chose is kept.
func (s *Store) SetRunModelIfEmpty(ctx context.Context, runID, model string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE runs SET model = ? WHERE id = ? AND model = ''`, model, runID); err != nil {
		return fmt.Errorf("set run model: %w", err)
	}
	return nil
}

func (s *Store) GetRun(ctx context.Context, id string) (*Run, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, session_id, workspace_id, parent_run_id, agent_id, model, role, safety_tier, external_id, status, prompt, final_output, error_text, started_at, ended_at
		 FROM runs WHERE id = ?`, id)
	return scanRun(row)
}

func (s *Store) ListRunsBySession(ctx context.Context, sessionID string) ([]*Run, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, session_id, workspace_id, parent_run_id, agent_id, model, role, safety_tier, external_id, status, prompt, final_output, error_text, started_at, ended_at
		 FROM runs WHERE session_id = ? ORDER BY started_at ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list runs by session: %w", err)
	}
	defer rows.Close()
	var out []*Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListRunMetaBySession lists a session's runs oldest first without their
// prompt, output and error text, for callers that only need run state.
func (s *Store) ListRunMetaBySession(ctx context.Context, sessionID string) ([]*Run, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, session_id, workspace_id, parent_run_id, agent_id, model, role, status, started_at, ended_at
		 FROM runs WHERE session_id = ? ORDER BY started_at ASC, rowid ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list run metadata by session: %w", err)
	}
	defer rows.Close()
	var out []*Run
	for rows.Next() {
		var run Run
		var parent, ended sql.NullString
		var started string
		if err := rows.Scan(&run.ID, &run.SessionID, &run.WorkspaceID, &parent, &run.AgentID, &run.Model, &run.Role, &run.Status, &started, &ended); err != nil {
			return nil, fmt.Errorf("scan run metadata: %w", err)
		}
		run.ParentRunID = parent.String
		run.StartedAt = parseTime(started)
		if ended.Valid && ended.String != "" {
			t := parseTime(ended.String)
			run.EndedAt = &t
		}
		out = append(out, &run)
	}
	return out, rows.Err()
}

// ListActiveRuns returns every queued or running run, oldest first.
func (s *Store) ListActiveRuns(ctx context.Context) ([]*Run, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, session_id, workspace_id, parent_run_id, agent_id, model, role, safety_tier, external_id, status, prompt, final_output, error_text, started_at, ended_at
		 FROM runs WHERE status IN (?, ?) ORDER BY started_at ASC, rowid ASC`, RunQueued, RunRunning)
	if err != nil {
		return nil, fmt.Errorf("list active runs: %w", err)
	}
	defer rows.Close()
	out := []*Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) ListRunsByWorkspace(ctx context.Context, workspaceID string, limit int) ([]*Run, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, session_id, workspace_id, parent_run_id, agent_id, model, role, safety_tier, external_id, status, prompt, final_output, error_text, started_at, ended_at
		 FROM runs WHERE workspace_id = ? ORDER BY started_at DESC, rowid DESC LIMIT ?`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("list runs by workspace: %w", err)
	}
	defer rows.Close()
	var out []*Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkRunEscalated records that a run's work was handed to a different kind
// of agent to finish. Routing counts an escalated run as a failure even
// though the run itself exited cleanly.
func (s *Store) MarkRunEscalated(ctx context.Context, runID string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE runs SET escalated_at = ? WHERE id = ? AND escalated_at IS NULL`,
		formatTime(time.Now().UTC()), runID); err != nil {
		return fmt.Errorf("mark run escalated: %w", err)
	}
	return nil
}

func (s *Store) UpdateRunStatus(ctx context.Context, runID, status, externalID, finalOutput, errText string, ended bool) error {
	var endedAt sql.NullString
	if ended {
		endedAt = sql.NullString{String: formatTime(time.Now().UTC()), Valid: true}
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE runs
		 SET status = ?,
		     external_id = CASE WHEN ? != '' THEN ? ELSE external_id END,
		     final_output = CASE WHEN ? != '' THEN ? ELSE final_output END,
		     error_text = CASE WHEN ? != '' THEN ? ELSE error_text END,
		     ended_at = COALESCE(?, ended_at)
		 WHERE id = ? AND (status NOT IN ('completed', 'failed', 'cancelled') OR status = ?)`,
		status, externalID, externalID, finalOutput, finalOutput, errText, errText, endedAt, runID, status,
	)
	if err != nil {
		return fmt.Errorf("update run status: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		if _, gerr := s.GetRun(ctx, runID); errors.Is(gerr, ErrNotFound) {
			return ErrNotFound
		}
	}
	return nil
}

func (s *Store) AppendRunEvent(ctx context.Context, runID string, seq int, kind, payloadJSON string) (*RunEvent, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO run_events (run_id, seq, kind, payload_json, created_at) VALUES (?, ?, ?, ?, ?)`,
		runID, seq, kind, payloadJSON, formatTime(now),
	)
	if err != nil {
		return nil, fmt.Errorf("append run event: %w", err)
	}
	id, _ := res.LastInsertId()
	return &RunEvent{
		ID:          id,
		RunID:       runID,
		Seq:         seq,
		Kind:        kind,
		PayloadJSON: payloadJSON,
		CreatedAt:   now,
	}, nil
}

func (s *Store) ListRunEvents(ctx context.Context, runID string, afterSeq int) ([]*RunEvent, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, run_id, seq, kind, payload_json, created_at
		 FROM run_events WHERE run_id = ? AND seq > ? ORDER BY seq ASC`, runID, afterSeq)
	if err != nil {
		return nil, fmt.Errorf("list run events: %w", err)
	}
	defer rows.Close()
	var out []*RunEvent
	for rows.Next() {
		var e RunEvent
		var created string
		if err := rows.Scan(&e.ID, &e.RunID, &e.Seq, &e.Kind, &e.PayloadJSON, &created); err != nil {
			return nil, fmt.Errorf("scan run event: %w", err)
		}
		e.CreatedAt = parseTime(created)
		out = append(out, &e)
	}
	return out, rows.Err()
}

func scanRun(r scanner) (*Run, error) {
	var run Run
	var parent, ended sql.NullString
	var started string
	if err := r.Scan(&run.ID, &run.SessionID, &run.WorkspaceID, &parent, &run.AgentID, &run.Model, &run.Role, &run.SafetyTier, &run.ExternalID, &run.Status, &run.Prompt, &run.FinalOutput, &run.ErrorText, &started, &ended); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan run: %w", err)
	}
	run.ParentRunID = parent.String
	run.StartedAt = parseTime(started)
	if ended.Valid && ended.String != "" {
		t := parseTime(ended.String)
		run.EndedAt = &t
	}
	return &run, nil
}

// --- Pending Merges ---

func (s *Store) CreatePendingMerge(ctx context.Context, projectID, workspaceID, runID, strategy string) (*PendingMerge, error) {
	pm := &PendingMerge{
		ID:          newID("mrg"),
		ProjectID:   projectID,
		WorkspaceID: workspaceID,
		RunID:       runID,
		Strategy:    strategy,
		Status:      MergeStatusPending,
		CreatedAt:   time.Now().UTC(),
	}
	var run sql.NullString
	if runID != "" {
		run = sql.NullString{String: runID, Valid: true}
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO pending_merges (id, project_id, workspace_id, run_id, strategy, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		pm.ID, pm.ProjectID, pm.WorkspaceID, run, pm.Strategy, pm.Status, formatTime(pm.CreatedAt),
	)
	if err != nil {
		return nil, fmt.Errorf("create pending merge: %w", err)
	}
	return pm, nil
}

func (s *Store) GetPendingMerge(ctx context.Context, id string) (*PendingMerge, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, project_id, workspace_id, run_id, strategy, status, created_at, resolved_at FROM pending_merges WHERE id = ?`, id)
	return scanPendingMerge(row)
}

func (s *Store) ListPendingMerges(ctx context.Context, projectID, status string) ([]*PendingMerge, error) {
	query := `SELECT id, project_id, workspace_id, run_id, strategy, status, created_at, resolved_at FROM pending_merges WHERE project_id = ?`
	args := []any{projectID}
	if status != "" {
		query += ` AND status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY created_at DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list pending merges: %w", err)
	}
	defer rows.Close()
	var out []*PendingMerge
	for rows.Next() {
		pm, err := scanPendingMerge(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, pm)
	}
	return out, rows.Err()
}

func (s *Store) ResolvePendingMerge(ctx context.Context, id, status string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE pending_merges SET status = ?, resolved_at = ? WHERE id = ? AND status = ?`,
		status, formatTime(time.Now().UTC()), id, MergeStatusPending,
	)
	if err != nil {
		return fmt.Errorf("resolve pending merge: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("resolve pending merge rows: %w", err)
	}
	if n == 0 {
		pm, err := s.GetPendingMerge(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check pending merge %q: %w", id, err)
		}
		return fmt.Errorf("merge %s is already %s: %w", id, pm.Status, ErrConflict)
	}
	return nil
}

// ClaimPendingMerge atomically transitions a pending merge to "merging" so
// concurrent approve/reject calls cannot race on git operations.
func (s *Store) ClaimPendingMerge(ctx context.Context, id string) (*PendingMerge, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE pending_merges SET status = 'merging' WHERE id = ? AND status = ?`,
		id, MergeStatusPending,
	)
	if err != nil {
		return nil, fmt.Errorf("claim pending merge: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("claim pending merge rows: %w", err)
	}
	if n == 0 {
		pm, err := s.GetPendingMerge(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("check pending merge %q: %w", id, err)
		}
		return nil, fmt.Errorf("merge %s is already %s: %w", id, pm.Status, ErrConflict)
	}
	return s.GetPendingMerge(ctx, id)
}

// ResetClaimedMerges returns merges left in "merging" by a daemon that stopped
// mid-merge to pending, so they can be approved or rejected again.
func (s *Store) ResetClaimedMerges(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE pending_merges SET status = ?, resolved_at = NULL WHERE status = 'merging'`,
		MergeStatusPending,
	)
	if err != nil {
		return 0, fmt.Errorf("reset claimed merges: %w", err)
	}
	return res.RowsAffected()
}

// FinishClaimedMerge transitions a claimed ("merging") merge to approved,
// rejected, or back to pending on failure.
func (s *Store) FinishClaimedMerge(ctx context.Context, id, status string) error {
	var resolved sql.NullString
	if status != MergeStatusPending {
		resolved = sql.NullString{String: formatTime(time.Now().UTC()), Valid: true}
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE pending_merges SET status = ?, resolved_at = ? WHERE id = ? AND status = 'merging'`,
		status, resolved, id,
	)
	if err != nil {
		return fmt.Errorf("finish claimed merge: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("finish claimed merge rows: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("merge %s is not claimed for merging: %w", id, ErrConflict)
	}
	return nil
}

func scanPendingMerge(r scanner) (*PendingMerge, error) {
	var pm PendingMerge
	var run, resolved sql.NullString
	var created string
	if err := r.Scan(&pm.ID, &pm.ProjectID, &pm.WorkspaceID, &run, &pm.Strategy, &pm.Status, &created, &resolved); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan pending merge: %w", err)
	}
	pm.RunID = run.String
	pm.CreatedAt = parseTime(created)
	if resolved.Valid && resolved.String != "" {
		t := parseTime(resolved.String)
		pm.ResolvedAt = &t
	}
	return &pm, nil
}
