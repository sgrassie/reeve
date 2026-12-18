package store

import (
	"context"
	"fmt"
	"time"
)

// RoutingOutcome carries only the inputs needed to compare past CLI run outcomes.
type RoutingOutcome struct {
	AgentID string
	Model   string
	Status  string
	Prompt  string
	// Escalated marks a run whose work was handed to a different kind of
	// agent to finish.
	Escalated bool
}

const maxRoutingOutcomesLimit = 500

func (s *Store) RecentRoutingOutcomes(ctx context.Context, projectID string, since time.Time, limit int) ([]RoutingOutcome, error) {
	if limit <= 0 {
		return nil, nil
	}
	if limit > maxRoutingOutcomesLimit {
		limit = maxRoutingOutcomesLimit
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.agent_id, COALESCE(r.model, ''), r.status, substr(r.prompt, 1, 4096), r.escalated_at IS NOT NULL
		FROM runs r JOIN sessions s ON s.id = r.session_id
		WHERE s.project_id = ? AND r.ended_at >= ?
		  AND r.role IN (?, ?) AND r.status IN (?, ?) AND r.error_text <> ?
		ORDER BY r.ended_at DESC, r.id ASC LIMIT ?`,
		projectID, formatTime(since), RoleOrchestrator, RoleWorker, RunCompleted, RunFailed, InterruptedByDaemonRestart, limit)
	if err != nil {
		return nil, fmt.Errorf("read routing outcomes: %w", err)
	}
	defer rows.Close()

	var outcomes []RoutingOutcome
	for rows.Next() {
		var outcome RoutingOutcome
		if err := rows.Scan(&outcome.AgentID, &outcome.Model, &outcome.Status, &outcome.Prompt, &outcome.Escalated); err != nil {
			return nil, fmt.Errorf("scan routing outcome: %w", err)
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, rows.Err()
}
