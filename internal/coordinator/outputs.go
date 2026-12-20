package coordinator

import (
	"context"
	"encoding/base64"
	"fmt"
	"unicode/utf8"

	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/outputs"
	"github.com/stuart/reeve/internal/store"
)

// outputsArea is the project outputs folder under the configured root.
func (c *Coordinator) outputsArea() *outputs.Area {
	return outputs.New(c.cfg.Daemon.OutputsRoot, c.store)
}

// OutputsDir is the project's outputs folder on the daemon's machine.
func (c *Coordinator) OutputsDir(projectID string) string {
	return c.outputsArea().Dir(projectID)
}

func (c *Coordinator) saveOutput(ctx context.Context, w outputs.Write) (*store.Output, error) {
	out, err := c.outputsArea().Put(ctx, w)
	if err != nil {
		return nil, err
	}
	// Published project-wide so every open view of the project refreshes.
	c.bus.Publish("output.saved", "", map[string]any{"project_id": out.ProjectID, "path": out.Path, "output": out})
	return out, nil
}

// PutOutputFile saves a file an agent wrote with files_put.
func (c *Coordinator) PutOutputFile(ctx context.Context, scope mcpserver.RunScope, in mcpserver.FilesPutInput) (*store.Output, error) {
	var content []byte
	switch in.Encoding {
	case "", "text":
		content = []byte(in.Content)
	case "base64":
		b, err := base64.StdEncoding.DecodeString(in.Content)
		if err != nil {
			return nil, fmt.Errorf("content is not valid base64: %w", err)
		}
		content = b
	default:
		return nil, fmt.Errorf("encoding must be text or base64, not %q", in.Encoding)
	}
	return c.saveOutput(ctx, outputs.Write{
		ProjectID: scope.ProjectID, Path: in.Path, Content: content,
		SessionID: scope.SessionID, RunID: scope.RunID, AgentID: scope.AgentID,
	})
}

// ListOutputFiles lists the run's project outputs for files_list.
func (c *Coordinator) ListOutputFiles(ctx context.Context, scope mcpserver.RunScope) ([]*store.Output, error) {
	return c.Outputs(ctx, scope.ProjectID)
}

// ReadOutputFile returns a file for files_read: text as text, anything else
// as base64.
func (c *Coordinator) ReadOutputFile(ctx context.Context, scope mcpserver.RunScope, path string) (*mcpserver.FileContent, error) {
	meta, body, err := c.OutputFile(ctx, scope.ProjectID, path)
	if err != nil {
		return nil, err
	}
	out := &mcpserver.FileContent{Path: meta.Path, ContentType: meta.ContentType, Size: meta.Size, Encoding: "text", Content: string(body)}
	if !utf8.Valid(body) {
		out.Encoding, out.Content = "base64", base64.StdEncoding.EncodeToString(body)
	}
	return out, nil
}

// Outputs lists a project's outputs.
func (c *Coordinator) Outputs(ctx context.Context, projectID string) ([]*store.Output, error) {
	if _, err := c.store.GetProject(ctx, projectID); err != nil {
		return nil, err
	}
	return c.outputsArea().List(ctx, projectID)
}

// OutputFile returns one output and its content.
func (c *Coordinator) OutputFile(ctx context.Context, projectID, path string) (*store.Output, []byte, error) {
	return c.outputsArea().Read(ctx, projectID, path)
}

// UploadOutput saves a file the user added.
func (c *Coordinator) UploadOutput(ctx context.Context, projectID, path string, content []byte) (*store.Output, error) {
	return c.saveOutput(ctx, outputs.Write{ProjectID: projectID, Path: path, Content: content})
}

// DeleteOutput removes an output.
func (c *Coordinator) DeleteOutput(ctx context.Context, projectID, path string) error {
	if err := c.outputsArea().Delete(ctx, projectID, path); err != nil {
		return err
	}
	c.bus.Publish("output.deleted", "", map[string]any{"project_id": projectID, "path": path})
	return nil
}
