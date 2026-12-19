package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const globalTemplates = `
[templates.codex-review]
description = "Review current worktree changes with Codex"
agent = "codex"
model = "gpt-6.3-astra"
workspace_mode = "reuse_worktree"
safety_tier = "read_only"
prompt = "Review the diff in this worktree for bugs."

[templates.log-summary]
description = "Summarise logs locally"
agent = "claude"
prompt = "Summarise the attached logs."
`

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTemplatesLoadFromGlobalConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, path, globalTemplates)
	cfg, err := LoadFiles(path)
	if err != nil {
		t.Fatal(err)
	}
	tpl, ok := cfg.Templates["codex-review"]
	if !ok || tpl.Agent != "codex" || tpl.Model != "gpt-6.3-astra" || tpl.WorkspaceMode != "reuse_worktree" || tpl.SafetyTier != SafetyReadOnly {
		t.Fatalf("codex-review = %+v (ok %v)", tpl, ok)
	}
}

func TestProjectTemplatesOverrideGlobalOnesByName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, path, globalTemplates)
	cfg, err := LoadFiles(path)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeFile(t, projectConfigPath(root), `
[templates.codex-review]
agent = "claude"
prompt = "Project-specific review."

[templates.test-gaps]
agent = "codex"
safety_tier = "worktree_auto"
prompt = "Add missing tests."
`)
	got, err := cfg.TemplatesForProject(root)
	if err != nil {
		t.Fatal(err)
	}
	if r := got["codex-review"]; r.Agent != "claude" || r.Model != "" || r.Prompt != "Project-specific review." {
		t.Fatalf("project template should replace the global one whole: %+v", r)
	}
	if got["log-summary"].Agent != "claude" {
		t.Fatalf("global-only template missing: %+v", got)
	}
	if got["test-gaps"].SafetyTier != SafetyWorktreeAuto {
		t.Fatalf("test-gaps = %+v", got["test-gaps"])
	}
	// The global config itself is left untouched.
	if cfg.Templates["codex-review"].Agent != "codex" {
		t.Fatalf("global templates were modified: %+v", cfg.Templates)
	}
}

func TestProjectTemplatesCannotRequestFullSafety(t *testing.T) {
	cfg := Default()
	root := t.TempDir()
	writeFile(t, projectConfigPath(root), `
[templates.yolo]
agent = "claude"
safety_tier = "full"
prompt = "Do anything."
`)
	got, err := cfg.TemplatesForProject(root)
	if err != nil {
		t.Fatal(err)
	}
	if got["yolo"].SafetyTier != "" {
		t.Fatalf("a repository must not grant full safety: %+v", got["yolo"])
	}
}

func TestTemplateValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		tpl  TemplateConfig
		name string
		want string
	}{
		"unknown agent":  {TemplateConfig{Agent: "nope", Prompt: "p"}, "t", "unknown agent"},
		"missing agent":  {TemplateConfig{Prompt: "p"}, "t", "agent is required"},
		"missing prompt": {TemplateConfig{Agent: "claude"}, "t", "prompt is required"},
		"bad safety":     {TemplateConfig{Agent: "claude", Prompt: "p", SafetyTier: "yolo"}, "t", "safety_tier"},
		"bad mode":       {TemplateConfig{Agent: "claude", Prompt: "p", WorkspaceMode: "existing"}, "t", "workspace_mode"},
		"bad name":       {TemplateConfig{Agent: "claude", Prompt: "p"}, "Bad Name", "name"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Default()
			cfg.Templates = map[string]TemplateConfig{tc.name: tc.tpl}
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
	bad := t.TempDir()
	writeFile(t, projectConfigPath(bad), "[templates.x]\nagent = \"ghost\"\nprompt = \"p\"\n")
	if _, err := Default().TemplatesForProject(bad); err == nil {
		t.Fatal("invalid project template should be reported")
	}
}

func TestTemplateRender(t *testing.T) {
	tpl := TemplateConfig{
		Agent: "codex", Model: "gpt-6.3-astra", WorkspaceMode: "reuse_worktree", SafetyTier: SafetyReadOnly,
		Prompt: "Review the diff.",
	}
	got := tpl.Render("codex-review", "Focus on auth.", "wt/auth")
	for _, want := range []string{
		`"codex-review" template`,
		"fleet_delegate",
		"agent: codex",
		"model: gpt-6.3-astra",
		"workspace_mode: reuse_worktree",
		"workspace_name: wt/auth",
		"safety_tier: read_only",
		"Review the diff.",
		"Focus on auth.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("render missing %q:\n%s", want, got)
		}
	}
	plain := TemplateConfig{Agent: "claude", Prompt: "Summarise."}.Render("s", "", "")
	if strings.Contains(plain, "model:") || strings.Contains(plain, "workspace_name") || strings.Contains(plain, "Additional instructions") {
		t.Fatalf("unset fields should be left out:\n%s", plain)
	}
}

func TestStartupProjectTemplatesDoNotLeakIntoOtherProjects(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeFile(t, GlobalConfigPath(), globalTemplates)
	startup := t.TempDir()
	writeFile(t, projectConfigPath(startup), `
[templates.codex-review]
agent = "claude"
prompt = "Startup project's own review."

[templates.startup-only]
agent = "claude"
prompt = "Only for the startup project."
`)
	cfg, err := Load(startup) // as reeved does with its working directory
	if err != nil {
		t.Fatal(err)
	}

	other, err := cfg.TemplatesForProject(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := other["startup-only"]; leaked {
		t.Fatalf("startup project template leaked: %+v", other)
	}
	if other["codex-review"].Agent != "codex" {
		t.Fatalf("global template overridden for another project: %+v", other["codex-review"])
	}
	global, err := cfg.TemplatesForProject("")
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := global["startup-only"]; leaked {
		t.Fatalf("startup project template in the global list: %+v", global)
	}

	own, err := cfg.TemplatesForProject(startup)
	if err != nil {
		t.Fatal(err)
	}
	if own["codex-review"].Agent != "claude" || own["startup-only"].Agent != "claude" {
		t.Fatalf("startup project should still see its templates: %+v", own)
	}
}
