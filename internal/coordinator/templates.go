package coordinator

import (
	"context"
	"fmt"
	"sort"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

// templatesFor returns the templates that apply to a project: the global ones
// overlaid with the project's .reeve/config.toml. An empty projectID gives the
// global templates.
func (c *Coordinator) templatesFor(ctx context.Context, projectID string) (map[string]config.TemplateConfig, error) {
	root := ""
	if projectID != "" {
		proj, err := c.store.GetProject(ctx, projectID)
		if err != nil {
			return nil, err
		}
		root = proj.RootPath
	}
	return c.cfg.TemplatesForProject(root)
}

// Templates lists the templates for a project, sorted by name.
func (c *Coordinator) Templates(ctx context.Context, projectID string) ([]config.NamedTemplate, error) {
	m, err := c.templatesFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]config.NamedTemplate, 0, len(m))
	for name, t := range m {
		out = append(out, config.NamedTemplate{Name: name, TemplateConfig: t})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// RenderTemplate builds the orchestrator prompt for a template.
func (c *Coordinator) RenderTemplate(ctx context.Context, projectID, name, extra, workspaceName string) (string, error) {
	m, err := c.templatesFor(ctx, projectID)
	if err != nil {
		return "", err
	}
	t, ok := m[name]
	if !ok {
		return "", fmt.Errorf("template %q: %w", name, store.ErrNotFound)
	}
	return t.Render(name, extra, workspaceName), nil
}
