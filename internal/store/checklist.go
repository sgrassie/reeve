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

// Checklist step statuses.
const (
	StepDone    = "done"
	StepActive  = "active"
	StepPending = "pending"
)

// Checklist limits.
const (
	MaxChecklistSteps = 20
	maxChecklistTitle = 200
	maxChecklistStep  = 300
)

// ChecklistStep is one line of a progress checklist.
type ChecklistStep struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

// Checklist is the latest progress an orchestrator posted for its session.
// Each post replaces the previous one.
type Checklist struct {
	SessionID string          `json:"session_id"`
	RunID     string          `json:"run_id,omitempty"`
	AgentID   string          `json:"agent_id,omitempty"`
	Title     string          `json:"title"`
	Steps     []ChecklistStep `json:"steps"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// Validate checks a checklist an agent supplied.
func (c *Checklist) Validate() error {
	if len(c.Title) > maxChecklistTitle {
		return fmt.Errorf("title is longer than %d characters", maxChecklistTitle)
	}
	if n := len(c.Steps); n == 0 || n > MaxChecklistSteps {
		return fmt.Errorf("give 1 to %d steps, not %d", MaxChecklistSteps, n)
	}
	for i, s := range c.Steps {
		if strings.TrimSpace(s.Text) == "" {
			return fmt.Errorf("step %d has no text", i)
		}
		if len(s.Text) > maxChecklistStep {
			return fmt.Errorf("step %d is longer than %d characters", i, maxChecklistStep)
		}
		switch s.Status {
		case StepDone, StepActive, StepPending:
		default:
			return fmt.Errorf("step %d status %q must be %s, %s or %s", i, s.Status, StepDone, StepActive, StepPending)
		}
	}
	return nil
}

// Progress counts finished steps.
func (c *Checklist) Progress() (done, total int) {
	for _, s := range c.Steps {
		if s.Status == StepDone {
			done++
		}
	}
	return done, len(c.Steps)
}

// Current is the first active step, or "" when none is.
func (c *Checklist) Current() string {
	for _, s := range c.Steps {
		if s.Status == StepActive {
			return s.Text
		}
	}
	return ""
}

// PutChecklist stores a session's checklist, replacing any earlier one.
func (s *Store) PutChecklist(ctx context.Context, c *Checklist) (*Checklist, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	out := *c
	out.UpdatedAt = time.Now().UTC()
	steps, err := json.Marshal(out.Steps)
	if err != nil {
		return nil, fmt.Errorf("encode checklist: %w", err)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO checklists (session_id, run_id, agent_id, title, steps_json, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(session_id) DO UPDATE SET run_id = excluded.run_id, agent_id = excluded.agent_id,
		 title = excluded.title, steps_json = excluded.steps_json, updated_at = excluded.updated_at`,
		out.SessionID, out.RunID, out.AgentID, out.Title, string(steps), formatTime(out.UpdatedAt))
	if err != nil {
		return nil, fmt.Errorf("put checklist: %w", err)
	}
	return &out, nil
}

// GetChecklist returns a session's checklist, or ErrNotFound.
func (s *Store) GetChecklist(ctx context.Context, sessionID string) (*Checklist, error) {
	var c Checklist
	var steps, updated string
	err := s.db.QueryRowContext(ctx,
		`SELECT session_id, run_id, agent_id, title, steps_json, updated_at FROM checklists WHERE session_id = ?`, sessionID,
	).Scan(&c.SessionID, &c.RunID, &c.AgentID, &c.Title, &steps, &updated)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get checklist: %w", err)
	}
	if err := json.Unmarshal([]byte(steps), &c.Steps); err != nil {
		return nil, fmt.Errorf("decode checklist: %w", err)
	}
	c.UpdatedAt = parseTime(updated)
	return &c, nil
}
