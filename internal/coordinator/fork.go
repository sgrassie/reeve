package coordinator

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/stuart/reeve/internal/store"
)

// ForkOptions describes a new session started from an existing one.
type ForkOptions struct {
	Title string
	// CheckpointID, when set, starts the fork in a new worktree holding that
	// checkpoint's files. Without it the new session is a side quest: it
	// shares the project but gets no worktree of its own.
	CheckpointID string
}

// ForkSession starts a session linked to its parent, on the parent's
// orchestrator and model. It returns the new worktree for a fork, or nil for
// a side quest. The parent is not touched, so it may keep running.
func (c *Coordinator) ForkSession(ctx context.Context, parentID string, opts ForkOptions) (*store.Session, *store.Workspace, error) {
	parent, err := c.store.GetSession(ctx, parentID)
	if err != nil {
		return nil, nil, err
	}
	proj, err := c.store.GetProject(ctx, parent.ProjectID)
	if err != nil {
		return nil, nil, err
	}

	var ws *store.Workspace
	title := strings.TrimSpace(opts.Title)
	if opts.CheckpointID != "" {
		cp, err := c.store.GetCheckpoint(ctx, opts.CheckpointID)
		if err != nil {
			return nil, nil, fmt.Errorf("checkpoint %s: %w", opts.CheckpointID, err)
		}
		src, err := c.store.GetWorkspace(ctx, cp.WorkspaceID)
		if err != nil {
			return nil, nil, fmt.Errorf("checkpoint %s workspace: %w", cp.ID, err)
		}
		if src.ProjectID != proj.ID {
			return nil, nil, fmt.Errorf("checkpoint %s belongs to another project: %w", cp.ID, store.ErrNotFound)
		}
		ws, err = c.git.CreateWorktreeFromCheckpoint(ctx, proj, "wt/fork-"+uuid.NewString()[:8], cp)
		if err != nil {
			return nil, nil, err
		}
		if title == "" {
			title = "Fork of " + parent.Title
		}
	} else if title == "" {
		title = "Side quest from " + parent.Title
	}

	child, err := c.store.CreateSession(ctx, proj.ID, title, parent.OrchestratorAgent, parent.OrchestratorModel)
	if err != nil {
		return nil, nil, err
	}
	var wsID string
	if ws != nil {
		wsID = ws.ID
	}
	if err := c.store.SetSessionOrigin(ctx, child.ID, parent.ID, opts.CheckpointID, wsID); err != nil {
		return nil, nil, err
	}
	if child, err = c.store.GetSession(ctx, child.ID); err != nil {
		return nil, nil, err
	}
	c.bus.Publish("session.created", child.ID, child)
	return child, ws, nil
}

// forkBrief tells a fork's or side quest's orchestrator where it came from.
func (c *Coordinator) forkBrief(ctx context.Context, sess *store.Session) string {
	if sess.ParentSessionID == "" {
		return ""
	}
	var b strings.Builder
	parentTitle := sess.ParentSessionID
	if parent, err := c.store.GetSession(ctx, sess.ParentSessionID); err == nil {
		parentTitle = parent.Title
	}
	b.WriteString("\n## Origin\n")
	if sess.ForkCheckpointID != "" {
		fmt.Fprintf(&b, "Forked from the session %q at checkpoint %s, to try another approach.", parentTitle, sess.ForkCheckpointID)
		if ws, err := c.store.GetWorkspace(ctx, sess.ForkWorkspaceID); err == nil {
			fmt.Fprintf(&b, " Its files are in the worktree `%s`: delegate edits there with fleet_delegate workspace_mode reuse_worktree and workspace_name `%s`, and leave the parent's worktrees alone.", ws.Name, ws.Name)
		}
	} else {
		fmt.Fprintf(&b, "Started as a side quest from the session %q, which carries on separately. Keep to the tangent you are given.", parentTitle)
	}
	b.WriteString("\n")
	if runs, err := c.store.ListRunsBySession(ctx, sess.ParentSessionID); err == nil {
		var recent []*store.Run
		for _, r := range runs {
			if r.Role == store.RoleOrchestrator && r.Status == store.RunCompleted {
				recent = append(recent, r)
			}
		}
		if len(recent) > 3 {
			recent = recent[len(recent)-3:]
		}
		if len(recent) > 0 {
			b.WriteString("Recent turns in the parent session:\n")
			for _, r := range recent {
				fmt.Fprintf(&b, "- Asked: %s\n  Answered: %s\n", clip(r.Prompt, 300), clip(r.FinalOutput, 500))
			}
		}
	}
	return b.String()
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
