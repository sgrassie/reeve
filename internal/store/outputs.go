package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// maxOutputPath caps an output's path length.
const maxOutputPath = 200

// Output records a deliverable in a project's outputs area: a report, a
// chart, an export. The file itself lives in the daemon's state folder (see
// internal/outputs); the store keeps what it is and who wrote it. Paths are
// slash-separated and relative to the project's outputs folder.
type Output struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	Path        string    `json:"path"`
	Size        int64     `json:"size"`
	ContentType string    `json:"content_type"`
	SHA256      string    `json:"sha256"`
	SessionID   string    `json:"session_id,omitempty"`
	RunID       string    `json:"run_id,omitempty"`
	AgentID     string    `json:"agent_id,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

var outputSegment = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// CleanOutputPath checks an output path: slash-separated segments of letters,
// digits, '.', '_' and '-', none starting with '.', so it can never climb out
// of the outputs folder or name a hidden file.
func CleanOutputPath(p string) (string, error) {
	if p == "" || len(p) > maxOutputPath {
		return "", fmt.Errorf("output path must be 1 to %d characters", maxOutputPath)
	}
	for _, seg := range strings.Split(p, "/") {
		if !outputSegment.MatchString(seg) {
			return "", fmt.Errorf("output path %q: use slash-separated names of letters, digits, '.', '_' and '-', not starting with '.'", p)
		}
	}
	return p, nil
}

// RecordOutput saves an output's details, replacing any at the same path.
// A replaced output keeps its ID and creation time.
func (s *Store) RecordOutput(ctx context.Context, o Output) (*Output, error) {
	p, err := CleanOutputPath(o.Path)
	if err != nil {
		return nil, err
	}
	if _, err := s.GetProject(ctx, o.ProjectID); err != nil {
		return nil, err
	}
	now := formatTime(time.Now().UTC())
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO project_outputs (id, project_id, path, size, content_type, sha256, session_id, run_id, agent_id, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (project_id, path) DO UPDATE SET
    size = excluded.size, content_type = excluded.content_type, sha256 = excluded.sha256,
    session_id = excluded.session_id, run_id = excluded.run_id, agent_id = excluded.agent_id,
    updated_at = excluded.updated_at`,
		newID("out"), o.ProjectID, p, o.Size, o.ContentType, o.SHA256, o.SessionID, o.RunID, o.AgentID, now, now,
	); err != nil {
		return nil, fmt.Errorf("save output: %w", err)
	}
	return s.GetOutput(ctx, o.ProjectID, p)
}

const outputColumns = `id, project_id, path, size, content_type, sha256, session_id, run_id, agent_id, created_at, updated_at`

func scanOutput(row interface{ Scan(dest ...any) error }) (*Output, error) {
	var o Output
	var created, updated string
	if err := row.Scan(&o.ID, &o.ProjectID, &o.Path, &o.Size, &o.ContentType, &o.SHA256, &o.SessionID, &o.RunID, &o.AgentID, &created, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	o.CreatedAt, o.UpdatedAt = parseTime(created), parseTime(updated)
	return &o, nil
}

// ListOutputs returns the project's outputs by path.
func (s *Store) ListOutputs(ctx context.Context, projectID string) ([]*Output, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+outputColumns+` FROM project_outputs WHERE project_id = ? ORDER BY path`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list outputs: %w", err)
	}
	defer rows.Close()
	var out []*Output
	for rows.Next() {
		o, err := scanOutput(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// GetOutput returns one output's details, or ErrNotFound.
func (s *Store) GetOutput(ctx context.Context, projectID, p string) (*Output, error) {
	return scanOutput(s.db.QueryRowContext(ctx, `SELECT `+outputColumns+` FROM project_outputs WHERE project_id = ? AND path = ?`, projectID, p))
}

// DeleteOutput removes one output's details, or returns ErrNotFound.
func (s *Store) DeleteOutput(ctx context.Context, projectID, p string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM project_outputs WHERE project_id = ? AND path = ?`, projectID, p)
	if err != nil {
		return fmt.Errorf("delete output: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
