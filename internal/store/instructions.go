package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// MaxInstructionsBytes caps a project's instructions. They go into every
// orchestrator and worker brief, so they are paid for on every turn.
const MaxInstructionsBytes = 8 * 1024

// Instructions is one version of a project's standing brief: its goal,
// constraints and conventions. Unlike memory it is not searched; it is always
// injected. Version 0 with an empty body means none have been written.
type Instructions struct {
	ProjectID string    `json:"project_id"`
	Version   int       `json:"version"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at,omitzero"`
}

// PutInstructions saves body as the project's next version. baseVersion is
// the version the edit started from; if another edit has landed since, it
// returns ErrConflict rather than overwrite it. An empty body clears the
// instructions, as a new version.
func (s *Store) PutInstructions(ctx context.Context, projectID, body string, baseVersion int) (*Instructions, error) {
	body = strings.TrimSpace(body)
	if len(body) > MaxInstructionsBytes {
		return nil, fmt.Errorf("instructions are %d bytes; the limit is %d", len(body), MaxInstructionsBytes)
	}
	if _, err := s.GetProject(ctx, projectID); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var current int
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM project_instructions WHERE project_id = ?`, projectID,
	).Scan(&current); err != nil {
		return nil, fmt.Errorf("read instructions version: %w", err)
	}
	if current != baseVersion {
		return nil, fmt.Errorf("instructions changed since version %d (now version %d): %w", baseVersion, current, ErrConflict)
	}
	out := &Instructions{ProjectID: projectID, Version: current + 1, Body: body, CreatedAt: time.Now().UTC()}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO project_instructions (project_id, version, body, created_at) VALUES (?, ?, ?, ?)`,
		out.ProjectID, out.Version, out.Body, formatTime(out.CreatedAt),
	); err != nil {
		return nil, fmt.Errorf("save instructions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// GetInstructions returns the project's latest instructions, or version 0
// with an empty body when none have been written.
func (s *Store) GetInstructions(ctx context.Context, projectID string) (*Instructions, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT project_id, version, body, created_at FROM project_instructions WHERE project_id = ? ORDER BY version DESC LIMIT 1`, projectID)
	in, err := scanInstructions(row)
	if errors.Is(err, ErrNotFound) {
		return &Instructions{ProjectID: projectID}, nil
	}
	return in, err
}

// GetInstructionsVersion returns one version, or ErrNotFound.
func (s *Store) GetInstructionsVersion(ctx context.Context, projectID string, version int) (*Instructions, error) {
	return scanInstructions(s.db.QueryRowContext(ctx,
		`SELECT project_id, version, body, created_at FROM project_instructions WHERE project_id = ? AND version = ?`, projectID, version))
}

// ListInstructionVersions returns every version, newest first.
func (s *Store) ListInstructionVersions(ctx context.Context, projectID string) ([]*Instructions, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT project_id, version, body, created_at FROM project_instructions WHERE project_id = ? ORDER BY version DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Instructions
	for rows.Next() {
		in, err := scanInstructions(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

func scanInstructions(row interface{ Scan(...any) error }) (*Instructions, error) {
	var in Instructions
	var created string
	if err := row.Scan(&in.ProjectID, &in.Version, &in.Body, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	in.CreatedAt = parseTime(created)
	return &in, nil
}
