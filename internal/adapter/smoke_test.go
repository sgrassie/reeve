//go:build smoke

package adapter

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stuart/mousagetes/internal/config"
	"github.com/stuart/mousagetes/internal/models"
)

func TestSmokeLlamaServerComplete(t *testing.T) {
	cfg := config.Default()
	cl := models.NewClient(cfg, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	res, err := cl.Complete(ctx, models.CompleteRequest{
		ModelAlias: "local-llama",
		Prompt:     "Reply with only the word OK.",
		MaxTokens:  16,
	})
	if err != nil {
		t.Fatalf("llama-server Complete failed: %v", err)
	}
	t.Logf("llama-server reply=%q tokens=(in=%d out=%d) dur=%dms", res.Content, res.InputTokens, res.OutputTokens, res.DurationMS)
	if strings.TrimSpace(res.Content) == "" {
		t.Fatalf("expected non-empty reply from llama-server")
	}
}

func TestSmokeClaudeHeadless(t *testing.T) {
	ad := NewClaude(config.AgentConfig{Binary: "claude", Pool: "claude-sub", DefaultSafety: config.SafetyReadOnly})
	if !ad.Health(context.Background()).Installed {
		t.Skip("claude binary not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var eventsSeen int
	res, err := ad.Run(ctx, RunRequest{
		RunID:      "smoke_claude",
		Prompt:     "Reply with only the word OK. Do not use any tools.",
		WorkDir:    t.TempDir(),
		SafetyTier: config.SafetyReadOnly,
	}, func(ev StreamEvent) {
		eventsSeen++
	})
	if err != nil {
		t.Fatalf("claude Run failed: %v", err)
	}
	t.Logf("claude extID=%q reply=%q usage=%+v events=%d", res.ExternalID, res.FinalOutput, res.Usage, eventsSeen)
	if res.ExternalID == "" || strings.TrimSpace(res.FinalOutput) == "" {
		t.Fatalf("expected non-empty ExternalID and FinalOutput, got %+v", res)
	}
}

func TestSmokeOpenCodeHeadless(t *testing.T) {
	ad := NewOpenCode(config.AgentConfig{Binary: "opencode", Pool: "claude-sub", DefaultSafety: config.SafetyReadOnly})
	if !ad.Health(context.Background()).Installed {
		t.Skip("opencode binary not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var eventsSeen int
	res, err := ad.Run(ctx, RunRequest{
		RunID:      "smoke_opencode",
		Prompt:     "Reply with only the word OK. Do not use any tools.",
		WorkDir:    t.TempDir(),
		SafetyTier: config.SafetyReadOnly,
	}, func(ev StreamEvent) {
		eventsSeen++
	})
	if err != nil {
		t.Fatalf("opencode Run failed: %v", err)
	}
	t.Logf("opencode extID=%q reply=%q usage=%+v events=%d", res.ExternalID, res.FinalOutput, res.Usage, eventsSeen)
	if strings.TrimSpace(res.FinalOutput) == "" {
		t.Fatalf("expected non-empty FinalOutput, got %+v", res)
	}
}

func TestSmokeAntigravityHeadless(t *testing.T) {
	ad := NewAntigravity(config.AgentConfig{Binary: "agy", Pool: "agy-sub", DefaultSafety: config.SafetyReadOnly})
	if !ad.Health(context.Background()).Installed {
		t.Skip("agy binary not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var eventsSeen int
	res, err := ad.Run(ctx, RunRequest{
		RunID:      "smoke_agy",
		Prompt:     "Reply with only the word OK. Do not use any tools.",
		WorkDir:    t.TempDir(),
		SafetyTier: config.SafetyReadOnly,
	}, func(ev StreamEvent) {
		eventsSeen++
	})
	if err != nil {
		t.Fatalf("agy Run failed: %v", err)
	}
	t.Logf("agy extID=%q reply=%q usage=%+v events=%d", res.ExternalID, res.FinalOutput, res.Usage, eventsSeen)
	if res.ExternalID == "" || strings.TrimSpace(res.FinalOutput) == "" {
		t.Fatalf("expected non-empty ExternalID and FinalOutput, got %+v", res)
	}
}

func TestSmokeCodexHeadless(t *testing.T) {
	ad := NewCodex(config.AgentConfig{Binary: "codex", Pool: "codex-sub", DefaultSafety: config.SafetyReadOnly})
	if !ad.Health(context.Background()).Installed {
		t.Skip("codex binary not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var eventsSeen int
	res, err := ad.Run(ctx, RunRequest{
		RunID:      "smoke_codex",
		Prompt:     "Reply with only the word OK. Do not run any commands.",
		WorkDir:    t.TempDir(),
		SafetyTier: config.SafetyReadOnly,
		ExtraArgs:  []string{"--skip-git-repo-check"},
	}, func(ev StreamEvent) {
		eventsSeen++
	})
	if err != nil {
		t.Fatalf("codex Run failed: %v", err)
	}
	t.Logf("codex extID=%q reply=%q usage=%+v rateLimits=%d events=%d", res.ExternalID, res.FinalOutput, res.Usage, len(res.RateLimits), eventsSeen)
	if res.ExternalID == "" || strings.TrimSpace(res.FinalOutput) == "" {
		t.Fatalf("expected non-empty ExternalID and FinalOutput, got %+v", res)
	}
}
