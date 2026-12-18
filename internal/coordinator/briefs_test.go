package coordinator

import (
	"context"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

func orchestratorBrief(t *testing.T, c *Coordinator, sess *store.Session) string {
	t.Helper()
	return c.buildOrchestratorSystemBrief(context.Background(), sess)
}

func TestOrchestratorBriefEconomy(t *testing.T) {
	c, _, sess, _ := localRecommender(t, nil)
	brief := orchestratorBrief(t, c, sess)
	for _, want := range []string{
		"`local-llama`", "free", "50176", "1 at a time", "fleet_recommend_agent", "local_guidance",
		"fleet_delegate", "fleet_wait", "fleet_message_worker", "fleet_handoff", "model_complete", "model_map",
		"acceptance criteria", "workspace_merge",
	} {
		if !strings.Contains(brief, want) {
			t.Errorf("orchestrator brief lacks %q:\n%s", want, brief)
		}
	}
}

func TestOrchestratorBriefNoLocal(t *testing.T) {
	never, _, sess := newTestCoordinatorWith(t, 1, adapter.NewMock("codex", "codex-sub", nil), withLocalWorker(""))
	down, _, downSess, llama := localRecommender(t, nil)
	llama.healthy.Store(false)
	_, _ = down.models.ProbeLlamaServer(context.Background(), "local-llama")
	for name, brief := range map[string]string{
		"never probed": orchestratorBrief(t, never, sess),
		"unreachable":  orchestratorBrief(t, down, downSess),
	} {
		for _, banned := range []string{"free", "model_map", "local_guidance"} {
			if strings.Contains(brief, banned) {
				t.Errorf("%s: brief mentions %q without a reachable local model:\n%s", name, banned, brief)
			}
		}
		if !strings.Contains(brief, "fleet_delegate") {
			t.Errorf("%s: brief lost its delegation guidance", name)
		}
	}
}

func TestOrchestratorBriefLocalModelWithoutWorker(t *testing.T) {
	llama := newFakeLlama(t)
	c, _, sess := newTestCoordinatorWith(t, 1, adapter.NewMock("codex", "codex-sub", nil), func(cfg *config.Config) {
		m := cfg.Models["local-llama"]
		m.BaseURL = llama.URL + "/v1"
		cfg.Models["local-llama"] = m
	})
	if _, err := c.models.ProbeLlamaServer(context.Background(), "local-llama"); err != nil {
		t.Fatal(err)
	}
	brief := orchestratorBrief(t, c, sess)
	if !strings.Contains(brief, "model_map") || !strings.Contains(brief, "free") {
		t.Fatalf("one-shot offload guidance missing:\n%s", brief)
	}
	if strings.Contains(brief, "local worker") {
		t.Fatalf("brief describes a local worker that is not declared:\n%s", brief)
	}
}

func TestPaidWorkerBrief(t *testing.T) {
	c, proj, _, _ := localRecommender(t, nil)
	instructions := c.workerInstructions(context.Background(), "codex", "gpt-paid")
	for _, want := range []string{"`local-llama`", "free", "model_complete", "model_map", "sub-agents", "secrets"} {
		if !strings.Contains(instructions, want) {
			t.Errorf("paid worker instructions lack %q: %s", want, instructions)
		}
	}
	if n := len(strings.Fields(instructions)); n > 110 {
		t.Errorf("paid worker instructions are %d words, want at most 110", n)
	}
	full := c.buildWorkerSystemBrief(context.Background(), proj.ID, "codex", "gpt-paid", 2048)
	if !strings.HasPrefix(full, instructions) {
		t.Errorf("brief does not start with the instructions: %s", full)
	}
	for _, banned := range []string{"fleet_delegate", "fleet_recommend_agent"} {
		if strings.Contains(full, banned) {
			t.Errorf("worker brief carries orchestrator guidance %q", banned)
		}
	}
}

func TestLocalWorkerBrief(t *testing.T) {
	ctx := context.Background()
	c, proj, _, _ := localRecommender(t, nil)
	for i := range 40 {
		if _, err := c.store.PutMemory(ctx, &store.MemoryEntry{ProjectID: proj.ID, TopicKey: "arch/topic-" + string(rune('a'+i%26)) + string(rune('a'+i/26)),
			Kind: "fact", Status: store.MemoryStatusCanonical, Content: strings.Repeat("durable project fact ", 8)}); err != nil {
			t.Fatal(err)
		}
	}
	instructions := c.workerInstructions(context.Background(), "codex", localWorkerModel)
	if strings.Contains(instructions, "model_complete") || strings.Contains(instructions, "model_map") {
		t.Errorf("local worker told to offload to itself: %s", instructions)
	}
	for _, want := range []string{"files the task names", "command output"} {
		if !strings.Contains(instructions, want) {
			t.Errorf("local worker instructions lack %q: %s", want, instructions)
		}
	}
	full := c.buildWorkerSystemBrief(ctx, proj.ID, "codex", localWorkerModel, 3072)
	// ProjectBrief treats its budget as a target and may overshoot by a line.
	if project := strings.TrimPrefix(full, instructions); len(project) > 1024+128 {
		t.Errorf("local worker project brief is %d bytes, want about 1024", len(project))
	}
	paid := c.buildWorkerSystemBrief(ctx, proj.ID, "codex", "gpt-paid", 3072)
	if len(paid) <= len(full) {
		t.Errorf("expected the paid worker to receive a larger project brief (%d vs %d)", len(paid), len(full))
	}
}

func TestPaidWorkerBriefServerDown(t *testing.T) {
	c, _, _, llama := localRecommender(t, nil)
	llama.healthy.Store(false)
	_, _ = c.models.ProbeLlamaServer(context.Background(), "local-llama")
	if got := c.workerInstructions(context.Background(), "codex", "gpt-paid"); got != "" {
		t.Fatalf("offload text sent while the local server is down: %s", got)
	}
}

// The fixture registers no opencode adapter, so a worker declared on it is
// never offered by fleet_recommend_agent; the brief must not promise one.
func TestOrchestratorBriefWorkerAgentNotInstalled(t *testing.T) {
	c, proj, sess, _ := localRecommender(t, func(cfg *config.Config) {
		m := cfg.Models["local-llama"]
		m.WorkerAgent, m.WorkerModel = "opencode", "llamacpp/qwen4"
		cfg.Models["local-llama"] = m
	})
	for _, cand := range recommend(t, c, proj.ID, "Implement a retry helper").Candidates {
		if cand.Free {
			t.Fatalf("fixture offers a local worker: %+v", cand)
		}
	}
	brief := orchestratorBrief(t, c, sess)
	if !strings.Contains(brief, "model_map") || !strings.Contains(brief, "free") {
		t.Fatalf("one-shot offload guidance missing:\n%s", brief)
	}
	if strings.Contains(brief, "local worker") || strings.Contains(brief, "local_guidance") {
		t.Fatalf("brief describes a local worker whose CLI is not installed:\n%s", brief)
	}
}
