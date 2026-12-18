package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLoadFilesOverlayAndOverride(t *testing.T) {
	dir := t.TempDir()
	globalPath := filepath.Join(dir, "global.toml")
	projectPath := filepath.Join(dir, "project.toml")

	globalTOML := `
[daemon]
listen = "127.0.0.1:9999"
require_merge_approval = true

[pools.agy-sub]
soft_limit_5h = 500000

[agents.claude]
default_model = "custom-claude"
model_choices = ["custom-claude", "another-claude"]

[agents.claude.model_strengths]
"custom-claude" = ["architecture", "review"]
"another-claude" = ["testing"]
`
	projectTOML := `
[daemon]
default_orchestrator = "codex"
require_merge_approval = false

[agents.claude]
default_model = ""
model_choices = []

[agents.claude.model_strengths]
"custom-claude" = []
"project-claude" = ["debugging"]

[agents.codex]
default_model = "custom-codex"

[models.custom-vllm]
base_url = "http://127.0.0.1:8001/v1"
model = "qwen3-coder"
pool = "local-llama"
kind = "openai"
`
	if err := os.WriteFile(globalPath, []byte(globalTOML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectPath, []byte(projectTOML), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadFiles(globalPath, projectPath)
	if err != nil {
		t.Fatalf("LoadFiles failed: %v", err)
	}
	if cfg.Daemon.Listen != "127.0.0.1:9999" {
		t.Fatalf("expected listen 127.0.0.1:9999, got %q", cfg.Daemon.Listen)
	}
	if cfg.Daemon.DefaultOrchestrator != "codex" {
		t.Fatalf("expected default_orchestrator codex, got %q", cfg.Daemon.DefaultOrchestrator)
	}
	if cfg.Daemon.MergeApprovalRequired() {
		t.Fatalf("expected project override require_merge_approval=false")
	}
	if cfg.Pools["agy-sub"].PlanType != PlanSub5h7d {
		t.Fatalf("expected agy-sub default plan_type sub_5h_7d, got %q", cfg.Pools["agy-sub"].PlanType)
	}
	if cfg.Pools["agy-sub"].SoftLimit5h != 500000 {
		t.Fatalf("expected soft_limit_5h=500000, got %d", cfg.Pools["agy-sub"].SoftLimit5h)
	}
	if cfg.Models["custom-vllm"].Model != "qwen3-coder" {
		t.Fatalf("expected custom-vllm model qwen3-coder, got %q", cfg.Models["custom-vllm"].Model)
	}
	if claude := cfg.Agents["claude"]; claude.DefaultModel != "" || len(claude.ModelChoices) != 0 {
		t.Fatalf("project should clear inherited model settings: %+v", claude)
	}
	strengths := cfg.Agents["claude"].ModelStrengths
	if cleared, exists := strengths["custom-claude"]; !exists || len(cleared) != 0 ||
		!slices.Equal(strengths["another-claude"], []string{"testing"}) ||
		!slices.Equal(strengths["project-claude"], []string{"debugging"}) {
		t.Fatalf("model strengths should overlay by model: %+v", strengths)
	}
	if codex := cfg.Agents["codex"]; codex.DefaultModel != "custom-codex" || !slices.Equal(codex.ModelChoices, []string{"gpt-6.3-astra"}) {
		t.Fatalf("custom default should preserve built-in model suggestions: %+v", codex)
	}
}

func TestValidateRejectsUnknownPool(t *testing.T) {
	cfg := Default()
	cfg.Agents["claude"] = AgentConfig{Binary: "claude", Pool: "does-not-exist"}
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected validation error for unknown pool")
	}
}
