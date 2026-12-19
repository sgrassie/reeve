package config

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Workspace modes a template may request, matching fleet_delegate.
const (
	WorkspaceNewWorktree   = "new_worktree"
	WorkspaceReuseWorktree = "reuse_worktree"
	WorkspaceReadOnly      = "read_only"
)

// TemplateConfig is a named, reusable delegation: [templates.<name>].
type TemplateConfig struct {
	Description   string `toml:"description" json:"description,omitempty"`
	Agent         string `toml:"agent" json:"agent"`
	Model         string `toml:"model" json:"model,omitempty"`
	WorkspaceMode string `toml:"workspace_mode" json:"workspace_mode,omitempty"`
	SafetyTier    string `toml:"safety_tier" json:"safety_tier,omitempty"`
	Prompt        string `toml:"prompt" json:"prompt"`
}

// NamedTemplate is a template with its name, as the API lists it.
type NamedTemplate struct {
	Name string `json:"name"`
	TemplateConfig
}

var templateName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func (c *Config) validateTemplates(templates map[string]TemplateConfig) error {
	for _, name := range sortedTemplateNames(templates) {
		t := templates[name]
		if !templateName.MatchString(name) {
			return fmt.Errorf("template name %q must be lower-case letters, digits, '-' or '_'", name)
		}
		if t.Agent == "" {
			return fmt.Errorf("template %q: agent is required", name)
		}
		if _, ok := c.Agents[t.Agent]; !ok {
			return fmt.Errorf("template %q: unknown agent %q", name, t.Agent)
		}
		if strings.TrimSpace(t.Prompt) == "" {
			return fmt.Errorf("template %q: prompt is required", name)
		}
		switch t.SafetyTier {
		case "", SafetyReadOnly, SafetyWorktreeAuto, SafetyFull:
		default:
			return fmt.Errorf("template %q: invalid safety_tier %q", name, t.SafetyTier)
		}
		switch t.WorkspaceMode {
		case "", WorkspaceNewWorktree, WorkspaceReuseWorktree, WorkspaceReadOnly:
		default:
			return fmt.Errorf("template %q: invalid workspace_mode %q (use new_worktree, reuse_worktree or read_only)", name, t.WorkspaceMode)
		}
	}
	return nil
}

func sortedTemplateNames(templates map[string]TemplateConfig) []string {
	names := make([]string, 0, len(templates))
	for name := range templates {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// projectTemplates applies a repository's templates over base. A project
// template replaces a global one of the same name. A repository may not grant
// full safety, so that tier is dropped and the orchestrator chooses.
func projectTemplates(base, project map[string]TemplateConfig) map[string]TemplateConfig {
	out := maps.Clone(base)
	if out == nil {
		out = map[string]TemplateConfig{}
	}
	for name, t := range project {
		if t.SafetyTier == SafetyFull {
			t.SafetyTier = ""
		}
		out[name] = t
	}
	return out
}

// TemplatesForProject returns the global templates overlaid with those in
// <projectRoot>/.reeve/config.toml. The receiver is not modified.
func (c *Config) TemplatesForProject(projectRoot string) (map[string]TemplateConfig, error) {
	if projectRoot == "" {
		return maps.Clone(c.Templates), nil
	}
	path := projectConfigPath(projectRoot)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return maps.Clone(c.Templates), nil
		}
		return nil, fmt.Errorf("read project config %s: %w", path, err)
	}
	var layer struct {
		Templates map[string]TemplateConfig `toml:"templates"`
	}
	if _, err := toml.Decode(string(data), &layer); err != nil {
		return nil, fmt.Errorf("decode project config %s: %w", path, err)
	}
	merged := projectTemplates(c.Templates, layer.Templates)
	if err := c.validateTemplates(merged); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return merged, nil
}

// Render turns the template into a prompt asking the orchestrator to delegate
// the task, with optional extra instructions and a worktree to use.
func (t TemplateConfig) Render(name, extra, workspaceName string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Use the %q template: delegate this task with fleet_delegate using these settings.\n", name)
	fmt.Fprintf(&b, "- agent: %s\n", t.Agent)
	if t.Model != "" {
		fmt.Fprintf(&b, "- model: %s\n", t.Model)
	}
	if t.WorkspaceMode != "" {
		fmt.Fprintf(&b, "- workspace_mode: %s\n", t.WorkspaceMode)
	}
	if workspaceName != "" {
		fmt.Fprintf(&b, "- workspace_name: %s\n", workspaceName)
	}
	if t.SafetyTier != "" {
		fmt.Fprintf(&b, "- safety_tier: %s\n", t.SafetyTier)
	}
	fmt.Fprintf(&b, "\nTask:\n%s\n", strings.TrimSpace(t.Prompt))
	if extra = strings.TrimSpace(extra); extra != "" {
		fmt.Fprintf(&b, "\nAdditional instructions:\n%s\n", extra)
	}
	return strings.TrimRight(b.String(), "\n")
}
