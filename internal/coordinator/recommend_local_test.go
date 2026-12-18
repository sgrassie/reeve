package coordinator

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func localRecommender(t *testing.T, mutate func(*config.Config)) (*Coordinator, *store.Project, *store.Session, *fakeLlama) {
	t.Helper()
	llama := newFakeLlama(t)
	c, proj, sess := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), func(cfg *config.Config) {
		withLocalWorker(llama.URL)(cfg)
		if mutate != nil {
			mutate(cfg)
		}
	})
	if _, err := c.models.ProbeLlamaServer(context.Background(), "local-llama"); err != nil {
		t.Fatal(err)
	}
	return c, proj, sess, llama
}

func localCandidate(t *testing.T, r Recommendation) (int, RecommendationCandidate) {
	t.Helper()
	found, at := 0, -1
	for i, cand := range r.Candidates {
		if cand.AgentID == "codex" && cand.Model == localWorkerModel {
			found++
			at = i
		}
	}
	if found != 1 {
		t.Fatalf("want exactly one local candidate, got %d in %+v", found, r.Candidates)
	}
	return at, r.Candidates[at]
}

func recommend(t *testing.T, c *Coordinator, projectID, prompt string) Recommendation {
	t.Helper()
	r, err := c.RecommendAgent(context.Background(), projectID, prompt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRecommendLocalFirstForStrength(t *testing.T) {
	c, proj, _, _ := localRecommender(t, nil)
	r := recommend(t, c, proj.ID, "Implement a retry helper")
	at, cand := localCandidate(t, r)
	if at != 0 || cand.Pool != "local-llama" || !cand.Free || cand.ContextTokens != 50176 || cand.Blocked {
		t.Fatalf("local candidate at %d: %+v", at, cand)
	}
	for _, want := range []string{"Free local model", "Runs one task at a time", "Configured strength for implementation"} {
		if !slices.Contains(cand.Reasons, want) {
			t.Errorf("reasons %v lack %q", cand.Reasons, want)
		}
	}
	if !strings.Contains(r.LocalGuidance, "delegate") || !strings.Contains(r.LocalGuidance, "verify") {
		t.Fatalf("guidance = %q", r.LocalGuidance)
	}
	for _, other := range r.Candidates[1:] {
		if other.Free {
			t.Fatalf("paid candidate marked free: %+v", other)
		}
	}
}

func paidStrength(kind string) func(*config.Config) {
	return func(cfg *config.Config) {
		a := cfg.Agents["claude"]
		a.ModelStrengths = map[string][]string{a.ModelChoices[0]: {kind}}
		cfg.Agents["claude"] = a
	}
}

func TestRecommendLocalNotFirstOutsideStrength(t *testing.T) {
	c, proj, _, _ := localRecommender(t, paidStrength("architecture"))
	r := recommend(t, c, proj.ID, "Design the system architecture")
	at, cand := localCandidate(t, r)
	if at == 0 || r.Candidates[0].AgentID != "claude" {
		t.Fatalf("expected the paid specialist first: %+v", r.Candidates)
	}
	if !slices.Contains(cand.Reasons, "Outside local model strengths (architecture)") || slices.Contains(cand.Reasons, "Free local model") {
		t.Fatalf("reasons = %v", cand.Reasons)
	}
	if !strings.Contains(r.LocalGuidance, "paid agent") || !strings.Contains(r.LocalGuidance, "model_complete") {
		t.Fatalf("guidance = %q", r.LocalGuidance)
	}
}

func TestRecommendLocalBlockedWhenUnreachable(t *testing.T) {
	c, proj, _, llama := localRecommender(t, nil)
	llama.healthy.Store(false)
	r := recommend(t, c, proj.ID, "Implement a retry helper")
	at, cand := localCandidate(t, r)
	if !cand.Blocked || !slices.Contains(cand.Reasons, "Local server unreachable") || at == 0 {
		t.Fatalf("local candidate at %d: %+v", at, cand)
	}
	if !strings.Contains(r.LocalGuidance, "unavailable") {
		t.Fatalf("guidance = %q", r.LocalGuidance)
	}
}

func TestRecommendLocalKeepsRankWhileBusy(t *testing.T) {
	c, proj, _, llama := localRecommender(t, paidStrength("implementation"))
	llama.busy.Store(true)
	// The probe records 100% slot use for the local pool.
	if _, err := c.models.ProbeLlamaServer(context.Background(), "local-llama"); err != nil {
		t.Fatal(err)
	}
	at, cand := localCandidate(t, recommend(t, c, proj.ID, "Implement a retry helper"))
	if at != 0 || cand.Blocked || !slices.Contains(cand.Reasons, "Local server busy: runs queue") {
		t.Fatalf("busy local candidate at %d: %+v", at, cand)
	}
}

func TestRecommendLocalDemotedAfterEscalations(t *testing.T) {
	ctx := context.Background()
	// Default configuration: no paid agent declares a strength.
	c, proj, sess, _ := localRecommender(t, nil)
	ws, err := c.store.GetWorkspaceByName(ctx, proj.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	seed := func(n int) {
		t.Helper()
		for range n {
			run, err := c.store.CreateRun(ctx, &store.Run{WorkspaceID: ws.ID, SessionID: sess.ID,
				AgentID: "codex", Model: localWorkerModel, Prompt: "Implement the parser", Role: store.RoleWorker})
			if err != nil {
				t.Fatal(err)
			}
			if err := c.store.UpdateRunStatus(ctx, run.ID, store.RunCompleted, "", "", "", true); err != nil {
				t.Fatal(err)
			}
			if err := c.store.MarkRunEscalated(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	seed(2)
	if at, _ := localCandidate(t, recommend(t, c, proj.ID, "Implement a retry helper")); at != 0 {
		t.Fatalf("two escalations should not yet demote the local worker (at %d)", at)
	}
	seed(1)
	r := recommend(t, c, proj.ID, "Implement a retry helper")
	at, cand := localCandidate(t, r)
	if at == 0 || r.Candidates[0].Free {
		t.Fatalf("three escalations should rank a paid agent first: %+v", r.Candidates)
	}
	if !slices.Contains(cand.Reasons, "Project history: 0 of 3 similar runs completed") ||
		!slices.Contains(cand.Reasons, "Local preference withheld: most similar runs fell short") ||
		slices.Contains(cand.Reasons, "Free local model") {
		t.Fatalf("reasons = %v", cand.Reasons)
	}
	// Another kind of task is unaffected.
	if at, _ := localCandidate(t, recommend(t, c, proj.ID, "Write documentation for the README")); at != 0 {
		t.Fatalf("escalations for implementation demoted the local worker for documentation (at %d)", at)
	}
	if !strings.Contains(r.LocalGuidance, "paid agent") {
		t.Fatalf("guidance = %q", r.LocalGuidance)
	}
}

func TestRecommendNoDuplicateForWorkerModel(t *testing.T) {
	c, proj, _, _ := localRecommender(t, func(cfg *config.Config) {
		a := cfg.Agents["codex"]
		a.ModelChoices = append(a.ModelChoices, localWorkerModel)
		cfg.Agents["codex"] = a
	})
	_, cand := localCandidate(t, recommend(t, c, proj.ID, "Implement a retry helper"))
	if !cand.Free || cand.Pool != "local-llama" {
		t.Fatalf("the declared-worker candidate must win: %+v", cand)
	}
}

// With no strengths configured for paid agents (the default) and some quota
// pressure on them, an out-of-strength local worker must still not be
// proposed first.
func TestRecommendOutOfStrengthLocalStaysBelowPaid(t *testing.T) {
	ctx := context.Background()
	c, proj, _, _ := localRecommender(t, nil)
	for pool, pct := range map[string]float64{"claude-sub": 70, "codex-sub": 65} {
		if err := c.quota.RecordSnapshot(ctx, store.QuotaSnapshot{PoolID: pool, WindowKind: "5h", Source: quota.SourceCLILive, UtilizationPct: &pct, ObservedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	r := recommend(t, c, proj.ID, "Design the system architecture")
	at, cand := localCandidate(t, r)
	if at == 0 || r.Candidates[0].Free || r.Candidates[0].Blocked {
		t.Fatalf("out-of-strength local worker ranked first: %+v", r.Candidates)
	}
	if cand.Blocked {
		t.Fatalf("local candidate should stay available as a fallback: %+v", cand)
	}
	if !strings.Contains(r.LocalGuidance, "outside local strengths") {
		t.Fatalf("guidance = %q", r.LocalGuidance)
	}
}

func TestRecommendOutOfStrengthLocalGuidanceWhenOnlyOption(t *testing.T) {
	ctx := context.Background()
	c, proj, _, _ := localRecommender(t, nil)
	full := 100.0
	for _, pool := range []string{"claude-sub", "codex-sub"} {
		if err := c.quota.RecordSnapshot(ctx, store.QuotaSnapshot{PoolID: pool, WindowKind: "5h", Source: quota.SourceCLILive, UtilizationPct: &full, ObservedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	r := recommend(t, c, proj.ID, "Design the system architecture")
	if at, _ := localCandidate(t, r); at != 0 {
		t.Fatalf("with every paid pool exhausted the local worker is the only option: %+v", r.Candidates)
	}
	if strings.Contains(r.LocalGuidance, "ranked first: delegate") || !strings.Contains(r.LocalGuidance, "outside local strengths") {
		t.Fatalf("guidance must warn, not endorse: %q", r.LocalGuidance)
	}
}
