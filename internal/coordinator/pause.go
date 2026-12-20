package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/stuart/reeve/internal/store"
)

// ErrProjectPaused is returned for new work in a paused project.
var ErrProjectPaused = errors.New("project is paused; resume it to run agents")

// SnoozeSession hides a session from attention until the given time. A new
// prompt to the session ends the snooze early.
func (c *Coordinator) SnoozeSession(ctx context.Context, sessionID string, until time.Time) (*store.Session, error) {
	if !until.After(time.Now()) {
		return nil, fmt.Errorf("snooze until %s is not in the future", until.Format(time.RFC3339))
	}
	return c.setSnooze(ctx, sessionID, &until)
}

// UnsnoozeSession ends a session's snooze.
func (c *Coordinator) UnsnoozeSession(ctx context.Context, sessionID string) (*store.Session, error) {
	return c.setSnooze(ctx, sessionID, nil)
}

func (c *Coordinator) setSnooze(ctx context.Context, sessionID string, until *time.Time) (*store.Session, error) {
	if err := c.store.SetSessionSnooze(ctx, sessionID, until); err != nil {
		return nil, err
	}
	sess, err := c.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	c.bus.Publish("session.snoozed", sess.ID, sess)
	return sess, nil
}

// PauseProject pauses a project, cancelling every queued or running run in
// it and refusing new ones, or resumes it and delivers answers that arrived
// meanwhile.
func (c *Coordinator) PauseProject(ctx context.Context, projectID string, paused bool) (*store.Project, error) {
	if err := c.store.SetProjectPaused(ctx, projectID, paused); err != nil {
		return nil, err
	}
	proj, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	c.bus.Publish("project.paused", "", proj)
	sessions, err := c.store.ListSessions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if !paused {
		for _, s := range sessions {
			go c.deliverAnswers(s.ID)
		}
		return proj, nil
	}
	inProject := map[string]bool{}
	for _, s := range sessions {
		inProject[s.ID] = true
	}
	runs, err := c.store.ListActiveRuns(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		if !inProject[r.SessionID] {
			continue
		}
		if err := c.CancelRun(ctx, r.ID); err != nil {
			slog.Warn("cancel run for pause", "run", r.ID, "err", err)
		}
	}
	return proj, nil
}

// checkNotPaused refuses new work in a paused project.
func (c *Coordinator) checkNotPaused(ctx context.Context, projectID string) error {
	proj, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	if proj.Paused {
		return ErrProjectPaused
	}
	return nil
}
