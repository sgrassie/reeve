package coordinator

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/stuart/reeve/internal/store"
)

// BeginInteractive takes the workspace's write lock for a person working in
// it by hand. It fails with store.ErrWorkspaceLock while a run or another
// interactive session holds the lock. The main checkout is refused: it is
// the user's own working copy and is never locked or checkpointed.
func (c *Coordinator) BeginInteractive(ctx context.Context, workspaceID string) (*store.InteractiveLease, error) {
	ws, err := c.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if ws.IsMain {
		return nil, fmt.Errorf("%q is your main checkout; open it directly instead", ws.Name)
	}
	lease := &store.InteractiveLease{
		ID:            store.InteractiveLeasePrefix + uuid.NewString()[:12],
		WorkspaceID:   ws.ID,
		WorkspaceName: ws.Name,
		Path:          ws.Path,
	}
	if err := c.store.AcquireWorkspaceLock(ctx, ws.ID, lease.ID); err != nil {
		if errors.Is(err, store.ErrWorkspaceLock) {
			if current, gerr := c.store.GetWorkspace(ctx, ws.ID); gerr == nil && current.LockRunID != "" {
				return nil, fmt.Errorf("%w: %q is held by %s", err, ws.Name, current.LockRunID)
			}
		}
		return nil, err
	}
	c.bus.Publish("workspace.interactive", "", map[string]any{"workspace_id": ws.ID, "workspace": ws.Name, "state": "started"})
	return lease, nil
}

// EndInteractive checkpoints any changes made during the session, so later
// handoffs see them, and releases the lock. The lock is released even when
// the checkpoint fails; that error is returned. It fails with
// store.ErrConflict when the lease no longer holds the lock.
func (c *Coordinator) EndInteractive(ctx context.Context, workspaceID, leaseID string) (*store.Checkpoint, error) {
	if ok, err := c.endAttachedSession(workspaceID, leaseID); ok {
		return nil, err
	}
	ws, err := c.store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if ws.LockRunID != leaseID {
		return nil, fmt.Errorf("%w: %q is not held by %s", store.ErrConflict, ws.Name, leaseID)
	}
	cp, cpErr := c.git.CheckpointIfChanged(ctx, ws, leaseID, "interactive session")
	if cpErr != nil {
		cpErr = fmt.Errorf("checkpoint after interactive session: %w", cpErr)
	}
	if err := c.store.ReleaseWorkspaceLock(ctx, ws.ID, leaseID); err != nil {
		return cp, errors.Join(cpErr, err)
	}
	c.bus.Publish("workspace.interactive", "", map[string]any{"workspace_id": ws.ID, "workspace": ws.Name, "state": "ended", "checkpoint_id": checkpointID(cp)})
	return cp, cpErr
}
