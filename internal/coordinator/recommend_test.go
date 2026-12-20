package coordinator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestClassifyRoutingTask(t *testing.T) {
	for prompt, want := range map[string]string{
		"Review the pull request": "review", "Fix the failing build": "debugging",
		"Add regression tests": "testing", "Add tests for the parser": "testing",
		"Implement a responsive layout": "frontend", "Update the README": "documentation",
		"Design the system architecture": "architecture", "Refactor the command": "refactoring",
		"Implement the command": "implementation", "Hello": "general",
		"contest entries": "general", "TEST coverage": "testing",
	} {
		if got := classifyRoutingTask(prompt); got != want {
			t.Errorf("%q classified as %q, want %q", prompt, got, want)
		}
	}
}

func TestRecommendAgentRanksConfiguredInstalledOptions(t *testing.T) {
	ctx := context.Background()
	c, project, _ := newTestCoordinator(t, 1, adapter.NewMock("codex", "codex-sub", nil))
	c.RegisterAdapter(adapter.NewMock("unconfigured", "codex-sub", nil))
	c.RegisterAdapter(adapter.NewOpenCode(config.AgentConfig{Binary: "/nonexistent/opencode"}))
	settings := c.cfg.Agents["codex"]
	settings.DefaultModel = "main"
	settings.ModelChoices = []string{"specialist", "main", " specialist ", ""}
	settings.ModelStrengths = map[string][]string{"specialist": {"testing"}, "unavailable": {"testing"}}
	c.cfg.Agents["codex"] = settings
	result, err := c.RecommendAgent(ctx, project.ID, "Add tests for the parser")
	if err != nil {
		t.Fatal(err)
	}
	if result.TaskKind != "testing" || len(result.Candidates) != 4 || result.Candidates[0].Model != "specialist" {
		t.Fatalf("unexpected recommendation %+v", result)
	}
	for _, candidate := range result.Candidates {
		if candidate.AgentID != "codex" && candidate.AgentID != "claude" {
			t.Fatalf("unexpected option %+v", candidate)
		}
	}
	result, err = c.RecommendAgent(ctx, project.ID, "hello")
	if err != nil || result.Candidates[0].AgentID != project.DefaultOrchestrator || result.Candidates[0].Model != "" {
		t.Fatalf("defaults must break evidence ties: %+v, %v", result, err)
	}
	if _, err := c.RecommendAgent(ctx, project.ID, " "); !errors.Is(err, ErrEmptyRecommendationPrompt) {
		t.Fatalf("blank prompt: %v", err)
	}
	if _, err := c.RecommendAgent(ctx, "absent", "hello"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown project: %v", err)
	}
	c.adapters = nil
	result, err = c.RecommendAgent(ctx, project.ID, "hello")
	if err != nil || result.Candidates == nil || len(result.Candidates) != 0 {
		t.Fatalf("expected empty candidates array, got %+v, %v", result, err)
	}
}

func TestRecommendAgentIgnoresDiscoveredModels(t *testing.T) {
	ctx := context.Background()
	c, project, _ := newTestCoordinator(t, 1, adapter.NewMock("codex", "codex-sub", nil))
	settings := c.cfg.Agents["codex"]
	settings.DefaultModel = "main"
	settings.ModelChoices = []string{"specialist"}
	c.cfg.Agents["codex"] = settings
	lister := &fakeModelLister{id: "codex", installed: true}
	lister.setList(func(context.Context) ([]string, error) {
		return []string{"discovered-a", "discovered-b"}, nil
	})
	c.RegisterAdapter(lister)
	waitFor(t, func() bool {
		fleet, err := c.Fleet(ctx)
		if err != nil {
			return false
		}
		for _, agent := range fleet.Agents {
			if agent.AgentID == "codex" {
				return slices.Contains(agent.ModelChoices, "discovered-a")
			}
		}
		return false
	})
	result, err := c.RecommendAgent(ctx, project.ID, "Add tests for the parser")
	if err != nil {
		t.Fatal(err)
	}
	var models []string
	for _, candidate := range result.Candidates {
		if candidate.AgentID == "codex" {
			models = append(models, candidate.Model)
		}
	}
	slices.Sort(models)
	if !slices.Equal(models, []string{"main", "specialist"}) {
		t.Fatalf("recommendation candidates = %v, want configured models only", models)
	}
}

func TestRecommendAgentUsesRelevantProjectHistoryAndQuota(t *testing.T) {
	ctx := context.Background()
	c, project, session := newTestCoordinator(t, 1, adapter.NewMock("codex", "codex-sub", nil))
	other, otherSession, err := c.CreateSession(ctx, initRepo(t), "other", "codex", "")
	if err != nil {
		t.Fatal(err)
	}
	seed := func(projectID, sessionID, agent, model, prompt, status, reason string) {
		t.Helper()
		ws, err := c.store.GetWorkspaceByName(ctx, projectID, "main")
		if err != nil {
			t.Fatal(err)
		}
		run, err := c.store.CreateRun(ctx, &store.Run{WorkspaceID: ws.ID, SessionID: sessionID,
			AgentID: agent, Model: model, Prompt: prompt, Role: store.RoleOrchestrator})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.store.UpdateRunStatus(ctx, run.ID, status, "", "", reason, true); err != nil {
			t.Fatal(err)
		}
	}
	model := c.cfg.Agents["codex"].ModelChoices[0]
	seed(project.ID, session.ID, "codex", model, "Debug a regression", store.RunCompleted, "")
	seed(project.ID, session.ID, "codex", model, "Debug a crash", store.RunFailed, "ordinary failure")
	seed(project.ID, session.ID, "codex", model, "Debug a panic", store.RunCompleted, "")
	seed(project.ID, session.ID, "codex", model, "Debug a crash", store.RunCancelled, "")
	seed(project.ID, session.ID, "codex", model, "Debug a crash", store.RunFailed, store.InterruptedByDaemonRestart)
	seed(project.ID, session.ID, "codex", model, "Add tests", store.RunFailed, "")
	seed(other.ID, otherSession.ID, "codex", model, "Debug a crash", store.RunFailed, "")
	recommend := func() Recommendation {
		t.Helper()
		result, err := c.RecommendAgent(ctx, project.ID, "Debug the stack trace")
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := recommend()
	if got := result.Candidates[0]; got.AgentID != "codex" || got.Model != model ||
		!slices.Contains(got.Reasons, "Project history: 2 of 3 similar runs completed") {
		t.Fatalf("wrong history ranking %+v", result)
	}

	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	if err := c.quota.RecordSnapshot(ctx, store.QuotaSnapshot{
		PoolID: "codex-sub", WindowKind: "5h", Source: quota.SourceRateLimitSnapped, ObservedAt: now, ResetsAt: &reset,
	}); err != nil {
		t.Fatal(err)
	}
	result = recommend()
	if result.Candidates[0].AgentID != "claude" || result.Candidates[0].Blocked {
		t.Fatalf("expected available alternative %+v", result)
	}
	for _, candidate := range result.Candidates {
		if candidate.AgentID == "codex" && (!candidate.Blocked || !strings.Contains(strings.Join(candidate.Reasons, " "), quota.SourceRateLimitSnapped)) {
			t.Fatalf("provider quota must affect both models %+v", result)
		}
	}

	full := 100.0
	if err := c.quota.RecordSnapshot(ctx, store.QuotaSnapshot{
		PoolID: "claude-sub", WindowKind: "7d", Source: quota.SourceCLILive, ObservedAt: now, UtilizationPct: &full,
	}); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range recommend().Candidates {
		if !candidate.Blocked {
			t.Fatalf("expected all candidates to be blocked, got %+v", candidate)
		}
	}
}

func TestRoutingQuotaDistinguishesSoftLimitAndObservedBlock(t *testing.T) {
	full := 100.0
	pool := config.PoolConfig{PlanType: config.PlanSub5h7d}
	status := quota.PoolStatus{Windows: map[string]quota.WindowStatus{
		"5h": {WindowKind: "5h", UtilizationPct: &full, UtilizationSource: quota.SourceEstimated, Source: quota.SourceManual},
	}}
	if penalty, blocked, reason := routingQuotaPressure("pool", pool, status); penalty <= 0 || blocked || !strings.Contains(reason, quota.SourceEstimated) {
		t.Fatalf("soft limit got %v, %v, %q", penalty, blocked, reason)
	}
	status.Windows["7d"] = quota.WindowStatus{WindowKind: "7d", UtilizationPct: &full, UtilizationSource: quota.SourceCLILive}
	if _, blocked, reason := routingQuotaPressure("pool", pool, status); !blocked || !strings.Contains(reason, quota.SourceCLILive) {
		t.Fatalf("observed limit got %v, %q", blocked, reason)
	}
	pool.PlanType = config.PlanSubShared
	if penalty, blocked, reason := routingQuotaPressure("pool", pool, status); penalty != 0 || blocked || reason != "Shared pool utilisation unavailable" {
		t.Fatalf("unknown shared limit got %v, %v, %q", penalty, blocked, reason)
	}
}
