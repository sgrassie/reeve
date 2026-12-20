package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PRWatch is a pull request whose checks and reviews a session is woken on.
type PRWatch struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	SessionID string `json:"session_id"`
	Owner     string `json:"owner"`
	Repo      string `json:"repo"`
	Number    int    `json:"number"`
	URL       string `json:"url"`
	// Active is cleared when the pull request is merged or closed, or the
	// user stops watching it.
	Active bool `json:"active"`
	// Ready is set while every check on the head commit passed.
	Ready bool `json:"ready"`
	// StateJSON is the watcher's memory between polls.
	StateJSON string    `json:"-"`
	LastError string    `json:"last_error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PRWatchFilter selects watches.
type PRWatchFilter struct {
	ProjectID  string
	SessionID  string
	ActiveOnly bool
}

// SetProjectWatchPRs turns the pull request watcher on or off for a project.
func (s *Store) SetProjectWatchPRs(ctx context.Context, projectID string, on bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE projects SET watch_prs = ? WHERE id = ?`, on, projectID)
	if err != nil {
		return fmt.Errorf("set watch_prs: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

const prWatchColumns = `id, project_id, session_id, owner, repo, number, active, ready, state_json, last_error, created_at, updated_at`

// AddPRWatch starts watching a pull request for a session. It returns the
// existing watch (restarted if it had stopped) when there is one; created
// reports whether the watch is new or restarted.
func (s *Store) AddPRWatch(ctx context.Context, w *PRWatch) (*PRWatch, bool, error) {
	sess, err := s.GetSession(ctx, w.SessionID)
	if err != nil {
		return nil, false, err
	}
	existing, err := s.queryPRWatches(ctx, `WHERE session_id = ? AND owner = ? AND repo = ? AND number = ?`, w.SessionID, w.Owner, w.Repo, w.Number)
	if err != nil {
		return nil, false, err
	}
	if len(existing) == 1 {
		old := existing[0]
		if old.Active {
			return old, false, nil
		}
		old.Active, old.Ready, old.StateJSON, old.LastError = true, false, "{}", ""
		if err := s.UpdatePRWatch(ctx, old); err != nil {
			return nil, false, err
		}
		return old, true, nil
	}
	now := time.Now().UTC()
	out := &PRWatch{
		ID: newID("prw"), ProjectID: sess.ProjectID, SessionID: w.SessionID, Owner: w.Owner, Repo: w.Repo, Number: w.Number,
		Active: true, StateJSON: "{}", CreatedAt: now, UpdatedAt: now,
	}
	out.URL = prWatchURL(out)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO pr_watches (`+prWatchColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		out.ID, out.ProjectID, out.SessionID, out.Owner, out.Repo, out.Number, out.Active, out.Ready, out.StateJSON, out.LastError,
		formatTime(out.CreatedAt), formatTime(out.UpdatedAt),
	); err != nil {
		return nil, false, fmt.Errorf("add pr watch: %w", err)
	}
	return out, true, nil
}

// UpdatePRWatch saves a watch's state, readiness, error and activity.
func (s *Store) UpdatePRWatch(ctx context.Context, w *PRWatch) error {
	w.UpdatedAt = time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`UPDATE pr_watches SET active = ?, ready = ?, state_json = ?, last_error = ?, updated_at = ? WHERE id = ?`,
		w.Active, w.Ready, w.StateJSON, w.LastError, formatTime(w.UpdatedAt), w.ID)
	if err != nil {
		return fmt.Errorf("update pr watch: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetPRWatch returns one watch, or ErrNotFound.
func (s *Store) GetPRWatch(ctx context.Context, id string) (*PRWatch, error) {
	ws, err := s.queryPRWatches(ctx, `WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(ws) == 0 {
		return nil, ErrNotFound
	}
	return ws[0], nil
}

// ListPRWatches returns matching watches, oldest first.
func (s *Store) ListPRWatches(ctx context.Context, f PRWatchFilter) ([]*PRWatch, error) {
	where, args := `WHERE 1 = 1`, []any{}
	if f.ProjectID != "" {
		where += ` AND project_id = ?`
		args = append(args, f.ProjectID)
	}
	if f.SessionID != "" {
		where += ` AND session_id = ?`
		args = append(args, f.SessionID)
	}
	if f.ActiveOnly {
		where += ` AND active = 1`
	}
	return s.queryPRWatches(ctx, where, args...)
}

// ReadyPRSessions returns the sessions with an active, green pull request.
func (s *Store) ReadyPRSessions(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT session_id FROM pr_watches WHERE active = 1 AND ready = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func (s *Store) queryPRWatches(ctx context.Context, where string, args ...any) ([]*PRWatch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+prWatchColumns+` FROM pr_watches `+where+` ORDER BY created_at, rowid`, args...)
	if err != nil {
		return nil, fmt.Errorf("list pr watches: %w", err)
	}
	defer rows.Close()
	var out []*PRWatch
	for rows.Next() {
		var w PRWatch
		var created, updated string
		if err := rows.Scan(&w.ID, &w.ProjectID, &w.SessionID, &w.Owner, &w.Repo, &w.Number, &w.Active, &w.Ready, &w.StateJSON, &w.LastError, &created, &updated); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, ErrNotFound
			}
			return nil, err
		}
		w.CreatedAt, w.UpdatedAt = parseTime(created), parseTime(updated)
		w.URL = prWatchURL(&w)
		out = append(out, &w)
	}
	return out, rows.Err()
}

func prWatchURL(w *PRWatch) string {
	return fmt.Sprintf("https://github.com/%s/%s/pull/%d", w.Owner, w.Repo, w.Number)
}
