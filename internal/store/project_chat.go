package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SessionKindProject marks a project's coordinator conversation.
const SessionKindProject = "project"

// Report kinds: what happened in a session that the project coordinator
// should hear about.
const (
	ReportTurnFinished   = "turn_finished"
	ReportTurnFailed     = "turn_failed"
	ReportDecisionOpened = "decision_opened"
)

// maxReportSummary caps a report's summary; the coordinator reads the session
// itself for more.
const maxReportSummary = 600

// SessionReport is a short note on a session's progress, queued for the
// project coordinator until its next turn.
type SessionReport struct {
	ID           string     `json:"id"`
	ProjectID    string     `json:"project_id"`
	SessionID    string     `json:"session_id"`
	SessionTitle string     `json:"session_title"`
	Kind         string     `json:"kind"`
	RunID        string     `json:"run_id,omitempty"`
	Summary      string     `json:"summary"`
	CreatedAt    time.Time  `json:"created_at"`
	DeliveredAt  *time.Time `json:"delivered_at,omitempty"`
}

// ReportFilter selects reports. Limit keeps only the newest that many.
type ReportFilter struct {
	ProjectID   string
	Undelivered bool
	Limit       int
}

// SetSessionKind sets a session's kind. A project has at most one project
// session; a second returns ErrConflict.
func (s *Store) SetSessionKind(ctx context.Context, sessionID, kind string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET kind = ? WHERE id = ?`, kind, sessionID)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return fmt.Errorf("project already has a coordinator session: %w", ErrConflict)
		}
		return fmt.Errorf("set session kind: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetProjectSession returns the project's coordinator session, or ErrNotFound.
func (s *Store) GetProjectSession(ctx context.Context, projectID string) (*Session, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT id FROM sessions WHERE project_id = ? AND kind = ?`, projectID, SessionKindProject).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.GetSession(ctx, id)
}

// CreateReport queues a report, filling in its ID, time and session title.
func (s *Store) CreateReport(ctx context.Context, r *SessionReport) (*SessionReport, error) {
	switch r.Kind {
	case ReportTurnFinished, ReportTurnFailed, ReportDecisionOpened:
	default:
		return nil, fmt.Errorf("unknown report kind %q", r.Kind)
	}
	sess, err := s.GetSession(ctx, r.SessionID)
	if err != nil {
		return nil, err
	}
	out := *r
	out.ID = newID("rep")
	out.ProjectID = sess.ProjectID
	out.SessionTitle = sess.Title
	out.Summary = clipText(strings.TrimSpace(out.Summary), maxReportSummary)
	out.CreatedAt = time.Now().UTC()
	out.DeliveredAt = nil
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO session_reports (id, project_id, session_id, kind, run_id, summary, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		out.ID, out.ProjectID, out.SessionID, out.Kind, out.RunID, out.Summary, formatTime(out.CreatedAt),
	); err != nil {
		return nil, fmt.Errorf("create report: %w", err)
	}
	return &out, nil
}

// ListReports returns matching reports, oldest first.
func (s *Store) ListReports(ctx context.Context, f ReportFilter) ([]*SessionReport, error) {
	q := `SELECT r.id, r.project_id, r.session_id, COALESCE(s.title, ''), r.kind, r.run_id, r.summary, r.created_at, r.delivered_at
	      FROM session_reports r LEFT JOIN sessions s ON s.id = r.session_id WHERE r.project_id = ?`
	args := []any{f.ProjectID}
	if f.Undelivered {
		q += ` AND r.delivered_at IS NULL`
	}
	q += ` ORDER BY r.created_at DESC, r.rowid DESC`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list reports: %w", err)
	}
	defer rows.Close()
	var out []*SessionReport
	for rows.Next() {
		var r SessionReport
		var created string
		var delivered sql.NullString
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.SessionID, &r.SessionTitle, &r.Kind, &r.RunID, &r.Summary, &created, &delivered); err != nil {
			return nil, err
		}
		r.CreatedAt = parseTime(created)
		if delivered.Valid {
			t := parseTime(delivered.String)
			r.DeliveredAt = &t
		}
		out = append(out, &r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// MarkReportsDelivered records that the coordinator has been given reports.
func (s *Store) MarkReportsDelivered(ctx context.Context, ids []string) error {
	now := formatTime(time.Now().UTC())
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `UPDATE session_reports SET delivered_at = ? WHERE id = ? AND delivered_at IS NULL`, now, id); err != nil {
			return fmt.Errorf("mark report delivered: %w", err)
		}
	}
	return nil
}

// clipText shortens s to at most max bytes on a rune boundary, adding "…".
func clipText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max - len("…")
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }
