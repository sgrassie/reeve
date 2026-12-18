package store

import (
	"context"
	"fmt"
	"time"
)

// RunProcess records the OS process backing a run so a restarted daemon can
// find and verify it.
type RunProcess struct {
	RunID     string
	PID       int
	StartedAt string // opaque start-time string from the OS
}

// RecordRunProcess upserts the agent subprocess identity for a run.
func (s *Store) RecordRunProcess(ctx context.Context, runID string, pid int, startedAt string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO run_processes (run_id, pid, started_at) VALUES (?, ?, ?)
		 ON CONFLICT(run_id) DO UPDATE SET pid = excluded.pid, started_at = excluded.started_at`,
		runID, pid, startedAt,
	)
	if err != nil {
		return fmt.Errorf("record run process: %w", err)
	}
	return nil
}

func (s *Store) DeleteRunProcess(ctx context.Context, runID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM run_processes WHERE run_id = ?`, runID); err != nil {
		return fmt.Errorf("delete run process: %w", err)
	}
	return nil
}

func (s *Store) ListRunProcesses(ctx context.Context) ([]RunProcess, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT run_id, pid, started_at FROM run_processes ORDER BY run_id`)
	if err != nil {
		return nil, fmt.Errorf("list run processes: %w", err)
	}
	defer rows.Close()
	var out []RunProcess
	for rows.Next() {
		var p RunProcess
		if err := rows.Scan(&p.RunID, &p.PID, &p.StartedAt); err != nil {
			return nil, fmt.Errorf("scan run process: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListLockedWorkspaces returns every workspace, across all projects, whose
// write lock is held.
func (s *Store) ListLockedWorkspaces(ctx context.Context) ([]*Workspace, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, project_id, name, path, branch, base_commit, is_main, lock_run_id, status, created_at
		 FROM workspaces WHERE lock_run_id IS NOT NULL AND lock_run_id != '' ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("list locked workspaces: %w", err)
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

const InterruptedByDaemonRestart = "interrupted by daemon restart"

// FailInterruptedRuns marks every running or queued run as failed with message
// and returns how many changed.
func (s *Store) FailInterruptedRuns(ctx context.Context, message string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE runs SET status = ?, error_text = ?, ended_at = ? WHERE status IN (?, ?)`,
		RunFailed, message, formatTime(time.Now().UTC()), RunRunning, RunQueued,
	)
	if err != nil {
		return 0, fmt.Errorf("fail interrupted runs: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("fail interrupted runs rows: %w", err)
	}
	return n, nil
}

// ResetRunningSessions returns running sessions to idle, keeping their native
// external session IDs so they can be resumed.
func (s *Store) ResetRunningSessions(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sessions SET status = ?, updated_at = ? WHERE status = ?`,
		SessionIdle, formatTime(time.Now().UTC()), SessionRunning,
	)
	if err != nil {
		return 0, fmt.Errorf("reset running sessions: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("reset running sessions rows: %w", err)
	}
	return n, nil
}
