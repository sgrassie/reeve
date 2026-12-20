package coordinator

import (
	"context"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/store"
)

func TestProjectInstructionsComeBeforeMemoryInEveryBrief(t *testing.T) {
	ctx := context.Background()
	c, proj, sess := newTestCoordinator(t, 1, adapter.NewMock("codex", "codex-sub", nil))
	if _, err := c.store.PutMemory(ctx, &store.MemoryEntry{ProjectID: proj.ID, TopicKey: "arch/db",
		Kind: "fact", Status: store.MemoryStatusCanonical, Content: "SQLite only"}); err != nil {
		t.Fatal(err)
	}
	if brief := c.buildOrchestratorSystemBrief(ctx, sess); strings.Contains(brief, "## Project instructions") {
		t.Fatalf("empty instructions still get a heading:\n%s", brief)
	}
	if _, err := c.store.PutInstructions(ctx, proj.ID, "Goal: ship v2. Never touch the billing module.", 0); err != nil {
		t.Fatal(err)
	}

	for name, brief := range map[string]string{
		"orchestrator": c.buildOrchestratorSystemBrief(ctx, sess),
		"worker":       c.buildWorkerSystemBrief(ctx, proj.ID, "codex", "gpt-paid", 2048),
	} {
		at := strings.Index(brief, "## Project instructions")
		rule := strings.Index(brief, "Never touch the billing module.")
		memory := strings.Index(brief, "## Shared Project Memory")
		if at < 0 || rule < at || memory < rule {
			t.Errorf("%s brief: instructions missing or not before memory (heading %d, rule %d, memory %d):\n%s", name, at, rule, memory, brief)
		}
	}
}
