package coordinator

import (
	"context"

	"github.com/stuart/reeve/internal/store"
)

// Instructions returns a project's latest instructions, or the given version
// when version > 0. It returns ErrNotFound for an unknown project.
func (c *Coordinator) Instructions(ctx context.Context, projectID string, version int) (*store.Instructions, error) {
	if _, err := c.store.GetProject(ctx, projectID); err != nil {
		return nil, err
	}
	if version > 0 {
		return c.store.GetInstructionsVersion(ctx, projectID, version)
	}
	return c.store.GetInstructions(ctx, projectID)
}

// InstructionVersions lists a project's instruction versions, newest first.
func (c *Coordinator) InstructionVersions(ctx context.Context, projectID string) ([]*store.Instructions, error) {
	if _, err := c.store.GetProject(ctx, projectID); err != nil {
		return nil, err
	}
	return c.store.ListInstructionVersions(ctx, projectID)
}

// UpdateInstructions saves a new version, refusing with ErrConflict when
// baseVersion is not the latest. Runs started afterwards get the new text.
func (c *Coordinator) UpdateInstructions(ctx context.Context, projectID, body string, baseVersion int) (*store.Instructions, error) {
	in, err := c.store.PutInstructions(ctx, projectID, body, baseVersion)
	if err != nil {
		return nil, err
	}
	c.bus.Publish("instructions.updated", "", map[string]any{"project_id": projectID, "version": in.Version})
	return in, nil
}
