package coordinator

import (
	"context"
	"errors"
	"strings"

	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

// UpdateChecklist replaces the session's progress checklist.
func (c *Coordinator) UpdateChecklist(ctx context.Context, scope mcpserver.RunScope, in mcpserver.ChecklistInput) (*store.Checklist, error) {
	steps := make([]store.ChecklistStep, len(in.Steps))
	for i, s := range in.Steps {
		steps[i] = store.ChecklistStep{Text: strings.TrimSpace(s.Text), Status: strings.TrimSpace(s.Status)}
	}
	cl, err := c.store.PutChecklist(ctx, &store.Checklist{
		SessionID: scope.SessionID,
		RunID:     scope.RunID,
		AgentID:   scope.AgentID,
		Title:     strings.TrimSpace(in.Title),
		Steps:     steps,
	})
	if err != nil {
		return nil, err
	}
	c.bus.Publish("checklist.updated", cl.SessionID, cl)
	return cl, nil
}

// Checklist returns the session's checklist, or nil when it has none.
func (c *Coordinator) Checklist(ctx context.Context, sessionID string) (*store.Checklist, error) {
	cl, err := c.store.GetChecklist(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return cl, err
}
