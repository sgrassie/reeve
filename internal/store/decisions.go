package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Decision statuses.
const (
	DecisionOpen     = "open"
	DecisionAnswered = "answered"
)

// Decision limits.
const (
	MinDecisionOptions = 2
	MaxDecisionOptions = 4
)

// DecisionOption is one answer the user can pick.
type DecisionOption struct {
	Label       string `json:"label"`
	Consequence string `json:"consequence,omitempty"`
}

// Decision is a structured question an agent put to the user.
type Decision struct {
	ID          string           `json:"id"`
	ProjectID   string           `json:"project_id"`
	SessionID   string           `json:"session_id"`
	RunID       string           `json:"run_id,omitempty"`
	AgentID     string           `json:"agent_id,omitempty"`
	Role        string           `json:"role"`
	Question    string           `json:"question"`
	Options     []DecisionOption `json:"options"`
	Recommended int              `json:"recommended"`
	// Reversible tells the agent it may carry on with the recommended
	// option while it waits.
	Reversible bool   `json:"reversible"`
	Status     string `json:"status"`
	// Chosen is the index of the option the user picked.
	Chosen      *int       `json:"chosen,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	AnsweredAt  *time.Time `json:"answered_at,omitempty"`
	DeliveredAt *time.Time `json:"delivered_at,omitempty"`
}

// Validate checks the question and options an agent supplied.
func (d *Decision) Validate() error {
	if strings.TrimSpace(d.Question) == "" {
		return errors.New("question is required")
	}
	if n := len(d.Options); n < MinDecisionOptions || n > MaxDecisionOptions {
		return fmt.Errorf("give %d to %d options, not %d", MinDecisionOptions, MaxDecisionOptions, n)
	}
	for i, o := range d.Options {
		if strings.TrimSpace(o.Label) == "" {
			return fmt.Errorf("option %d has no label", i)
		}
	}
	if d.Recommended < 0 || d.Recommended >= len(d.Options) {
		return fmt.Errorf("recommended must be an option index from 0 to %d", len(d.Options)-1)
	}
	return nil
}

// DecisionFilter selects decisions. Empty fields match everything.
type DecisionFilter struct {
	ProjectID string
	SessionID string
	Status    string
	// Undelivered selects answered decisions not yet passed to the agent.
	Undelivered bool
}

func (s *Store) CreateDecision(ctx context.Context, d *Decision) (*Decision, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	out := *d
	out.ID = newID("dec")
	out.Status = DecisionOpen
	out.Chosen, out.AnsweredAt, out.DeliveredAt = nil, nil, nil
	out.CreatedAt = time.Now().UTC()
	opts, err := json.Marshal(out.Options)
	if err != nil {
		return nil, fmt.Errorf("encode decision options: %w", err)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO decisions (id, project_id, session_id, run_id, agent_id, role, question, options_json, recommended, reversible, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		out.ID, out.ProjectID, out.SessionID, out.RunID, out.AgentID, out.Role, out.Question, string(opts),
		out.Recommended, out.Reversible, out.Status, formatTime(out.CreatedAt))
	if err != nil {
		return nil, fmt.Errorf("create decision: %w", err)
	}
	return &out, nil
}

const decisionColumns = `id, project_id, session_id, run_id, agent_id, role, question, options_json, recommended, reversible, status, chosen, created_at, answered_at, delivered_at`

func (s *Store) GetDecision(ctx context.Context, id string) (*Decision, error) {
	return scanDecision(s.db.QueryRowContext(ctx, `SELECT `+decisionColumns+` FROM decisions WHERE id = ?`, id))
}

// ListDecisions returns matching decisions, oldest first.
func (s *Store) ListDecisions(ctx context.Context, f DecisionFilter) ([]*Decision, error) {
	query := `SELECT ` + decisionColumns + ` FROM decisions WHERE 1 = 1`
	var args []any
	if f.ProjectID != "" {
		query += ` AND project_id = ?`
		args = append(args, f.ProjectID)
	}
	if f.SessionID != "" {
		query += ` AND session_id = ?`
		args = append(args, f.SessionID)
	}
	if f.Status != "" {
		query += ` AND status = ?`
		args = append(args, f.Status)
	}
	if f.Undelivered {
		query += ` AND status = ? AND delivered_at IS NULL`
		args = append(args, DecisionAnswered)
	}
	query += ` ORDER BY created_at, id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list decisions: %w", err)
	}
	defer rows.Close()
	out := []*Decision{}
	for rows.Next() {
		d, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// AnswerDecision records the user's choice. Answering a decision that is not
// open returns ErrConflict.
func (s *Store) AnswerDecision(ctx context.Context, id string, chosen int) (*Decision, error) {
	d, err := s.GetDecision(ctx, id)
	if err != nil {
		return nil, err
	}
	if d.Status != DecisionOpen {
		return nil, fmt.Errorf("decision %s is %s: %w", id, d.Status, ErrConflict)
	}
	if chosen < 0 || chosen >= len(d.Options) {
		return nil, fmt.Errorf("option must be from 0 to %d", len(d.Options)-1)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE decisions SET status = ?, chosen = ?, answered_at = ? WHERE id = ? AND status = ?`,
		DecisionAnswered, chosen, formatTime(time.Now().UTC()), id, DecisionOpen)
	if err != nil {
		return nil, fmt.Errorf("answer decision: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("decision %s was answered already: %w", id, ErrConflict)
	}
	return s.GetDecision(ctx, id)
}

// MarkDecisionsDelivered records that the answers reached the agent.
func (s *Store) MarkDecisionsDelivered(ctx context.Context, ids []string) error {
	now := formatTime(time.Now().UTC())
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, `UPDATE decisions SET delivered_at = ? WHERE id = ? AND delivered_at IS NULL`, now, id); err != nil {
			return fmt.Errorf("mark decision delivered: %w", err)
		}
	}
	return nil
}

func scanDecision(r scanner) (*Decision, error) {
	var d Decision
	var opts, created string
	var chosen sql.NullInt64
	var answered, delivered sql.NullString
	if err := r.Scan(&d.ID, &d.ProjectID, &d.SessionID, &d.RunID, &d.AgentID, &d.Role, &d.Question, &opts,
		&d.Recommended, &d.Reversible, &d.Status, &chosen, &created, &answered, &delivered); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scan decision: %w", err)
	}
	if err := json.Unmarshal([]byte(opts), &d.Options); err != nil {
		return nil, fmt.Errorf("decode decision options: %w", err)
	}
	if chosen.Valid {
		c := int(chosen.Int64)
		d.Chosen = &c
	}
	d.CreatedAt = parseTime(created)
	if answered.Valid {
		t := parseTime(answered.String)
		d.AnsweredAt = &t
	}
	if delivered.Valid {
		t := parseTime(delivered.String)
		d.DeliveredAt = &t
	}
	return &d, nil
}
