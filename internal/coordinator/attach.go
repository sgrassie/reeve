package coordinator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"

	"github.com/google/uuid"
	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/store"
)

type attachedSession struct {
	workspaceID string
	release     func()
}

// BeginAttach prepares to resume a conversation in its CLI's interactive
// mode. id is a session ID or a worker run ID:
//
//   - A session resumes its orchestrator conversation in the main checkout.
//     The session is held busy until EndInteractive, so no turn runs
//     alongside; the main checkout is neither locked nor checkpointed.
//   - A worker run resumes the worker's conversation in its worktree, under
//     the worktree's write lock, and is checkpointed by EndInteractive.
func (c *Coordinator) BeginAttach(ctx context.Context, id string) (*store.InteractiveLease, error) {
	sess, err := c.store.GetSession(ctx, id)
	if err == nil {
		return c.attachSession(ctx, sess)
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	run, err := c.store.GetRun(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("no session or run %q: %w", id, err)
	}
	return c.attachWorker(ctx, run)
}

func (c *Coordinator) attachSession(ctx context.Context, sess *store.Session) (*store.InteractiveLease, error) {
	if sess.OrchestratorExtID == "" {
		return nil, fmt.Errorf("session %s has nothing to resume yet: send it a prompt first", sess.ID)
	}
	if _, err := c.getAdapter(sess.OrchestratorAgent); err != nil {
		return nil, err
	}
	mainWS, err := c.store.GetWorkspaceByName(ctx, sess.ProjectID, "main")
	if err != nil {
		return nil, fmt.Errorf("lookup main workspace: %w", err)
	}
	release, err := c.acquireSession(sess.ID)
	if err != nil {
		return nil, err
	}
	lease := &store.InteractiveLease{
		ID:            store.InteractiveLeasePrefix + uuid.NewString()[:12],
		WorkspaceID:   mainWS.ID,
		WorkspaceName: mainWS.Name,
		Path:          mainWS.Path,
		SessionID:     sess.ID,
		AgentID:       sess.OrchestratorAgent,
		Model:         sess.OrchestratorModel,
		ExternalID:    sess.OrchestratorExtID,
	}
	c.mu.Lock()
	c.attachedSessions[lease.ID] = attachedSession{workspaceID: mainWS.ID, release: release}
	c.mu.Unlock()
	return lease, nil
}

func (c *Coordinator) attachWorker(ctx context.Context, run *store.Run) (*store.InteractiveLease, error) {
	if run.Role == store.RoleOrchestrator {
		return nil, fmt.Errorf("run %s is an orchestrator turn: attach its session %s instead", run.ID, run.SessionID)
	}
	if run.Role != store.RoleWorker {
		return nil, fmt.Errorf("run %s (%s) has no conversation to resume", run.ID, run.Role)
	}
	if run.ExternalID == "" {
		return nil, fmt.Errorf("run %s has no conversation to resume", run.ID)
	}
	if _, err := c.getAdapter(run.AgentID); err != nil {
		return nil, err
	}
	lease, err := c.BeginInteractive(ctx, run.WorkspaceID)
	if err != nil {
		return nil, err
	}
	lease.AgentID, lease.Model, lease.ExternalID = run.AgentID, run.Model, run.ExternalID
	return lease, nil
}

// endAttachedSession releases a session lease. ok is false when leaseID is
// not one.
func (c *Coordinator) endAttachedSession(workspaceID, leaseID string) (ok bool, err error) {
	c.mu.Lock()
	a, ok := c.attachedSessions[leaseID]
	if ok && a.workspaceID == workspaceID {
		delete(c.attachedSessions, leaseID)
	}
	c.mu.Unlock()
	if !ok {
		return false, nil
	}
	if a.workspaceID != workspaceID {
		return true, fmt.Errorf("%w: lease %s is not for workspace %s", store.ErrConflict, leaseID, workspaceID)
	}
	a.release()
	return true, nil
}

// InteractiveCommand builds the command that resumes an attach lease's
// conversation in its CLI's interactive mode.
func (c *Coordinator) InteractiveCommand(lease *store.InteractiveLease) (*exec.Cmd, error) {
	if lease.ExternalID == "" {
		return nil, errors.New("lease has no conversation to resume")
	}
	ad, err := c.getAdapter(lease.AgentID)
	if err != nil {
		return nil, err
	}
	resumer, ok := ad.(adapter.InteractiveResumer)
	if !ok {
		return nil, fmt.Errorf("agent %q cannot resume a conversation interactively", lease.AgentID)
	}
	spec := resumer.InteractiveResume(lease.ExternalID, lease.Model)
	cmd := exec.Command(spec.Binary, spec.Args...)
	if len(spec.Env) > 0 {
		keys := make([]string, 0, len(spec.Env))
		for k := range spec.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		cmd.Env = os.Environ()
		for _, k := range keys {
			cmd.Env = append(cmd.Env, k+"="+spec.Env[k])
		}
	}
	return cmd, nil
}
