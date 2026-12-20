package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

// AskUser records a decision an agent put to the user. The session then waits
// on the user until it is answered.
func (c *Coordinator) AskUser(ctx context.Context, scope mcpserver.RunScope, in mcpserver.AskUserInput) (*store.Decision, error) {
	opts := make([]store.DecisionOption, len(in.Options))
	for i, o := range in.Options {
		opts[i] = store.DecisionOption{Label: strings.TrimSpace(o.Label), Consequence: strings.TrimSpace(o.Consequence)}
	}
	d, err := c.store.CreateDecision(ctx, &store.Decision{
		ProjectID:   scope.ProjectID,
		SessionID:   scope.SessionID,
		RunID:       scope.RunID,
		AgentID:     scope.AgentID,
		Role:        scope.Role,
		Question:    strings.TrimSpace(in.Question),
		Options:     opts,
		Recommended: in.Recommended,
		Reversible:  in.Reversible,
	})
	if err != nil {
		return nil, err
	}
	c.bus.Publish("decision.created", d.SessionID, d)
	if sess, err := c.store.GetSession(ctx, d.SessionID); err == nil {
		c.report(ctx, sess, store.ReportDecisionOpened, d.RunID, d.Question)
	}
	return d, nil
}

// ListDecisions returns decisions matching the filter, oldest first.
func (c *Coordinator) ListDecisions(ctx context.Context, f store.DecisionFilter) ([]*store.Decision, error) {
	return c.store.ListDecisions(ctx, f)
}

// AnswerDecision records the user's choice and passes it to the session's
// orchestrator: at once when the session is idle, otherwise as soon as its
// current turn ends.
func (c *Coordinator) AnswerDecision(ctx context.Context, id string, chosen int) (*store.Decision, error) {
	d, err := c.store.AnswerDecision(ctx, id, chosen)
	if err != nil {
		return nil, err
	}
	c.bus.Publish("decision.answered", d.SessionID, d)
	c.deliverAnswers(d.SessionID)
	return d, nil
}

// deliverAnswers starts an orchestrator turn carrying every answered decision
// the session has not yet been told about. A busy session is left alone: its
// turn calls this again when it ends.
func (c *Coordinator) deliverAnswers(sessionID string) {
	if c.baseCtx.Err() != nil {
		return
	}
	ctx := context.WithoutCancel(c.baseCtx)
	pending, err := c.store.ListDecisions(ctx, store.DecisionFilter{SessionID: sessionID, Undelivered: true})
	if err != nil || len(pending) == 0 {
		if err != nil {
			slog.Warn("list undelivered decisions", "session", sessionID, "err", err)
		}
		return
	}
	if _, err := c.StartPrompt(ctx, sessionID, answerPrompt(pending)); err != nil {
		if !errors.Is(err, ErrSessionBusy) {
			slog.Warn("deliver decision answers", "session", sessionID, "err", err)
		}
		return
	}
	ids := make([]string, len(pending))
	for i, d := range pending {
		ids[i] = d.ID
	}
	if err := c.store.MarkDecisionsDelivered(ctx, ids); err != nil {
		slog.Warn("mark decisions delivered", "session", sessionID, "err", err)
	}
}

// answerPrompt tells the orchestrator what the user chose.
func answerPrompt(decisions []*store.Decision) string {
	var b strings.Builder
	if len(decisions) == 1 {
		b.WriteString("The user answered a decision.\n")
	} else {
		fmt.Fprintf(&b, "The user answered %d decisions.\n", len(decisions))
	}
	for _, d := range decisions {
		chosen := d.Options[*d.Chosen]
		fmt.Fprintf(&b, "\n%s: %s\nAnswer: %s", d.ID, d.Question, chosen.Label)
		if *d.Chosen == d.Recommended {
			b.WriteString(" (your recommendation)")
		}
		if d.Role == store.RoleWorker && d.RunID != "" {
			fmt.Fprintf(&b, "\nAsked by worker run %s; pass the answer on with fleet_message_worker if it is still running.", d.RunID)
		}
		b.WriteString("\n")
	}
	b.WriteString("\nContinue the work with these answers.")
	return b.String()
}
