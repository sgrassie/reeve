package coordinator

import (
	"context"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
)

func TestOrchestratorBriefDelegationGuidance(t *testing.T) {
	orch := adapter.NewMock("codex", "codex-sub", nil)
	c, _, sess := newTestCoordinator(t, 1, orch)
	if _, err := c.SwitchOrchestrator(context.Background(), sess.ID, orch.ID(), ""); err != nil {
		t.Fatal(err)
	}
	const prompt = "Add tests for the parser"
	called := false
	orch.SetHandler(func(_ context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		called = true
		if req.Prompt != prompt {
			t.Errorf("user prompt changed: %q", req.Prompt)
		}
		for _, want := range []string{"fleet_recommend_agent", "fleet_delegate", "model_complete", "fleet_wait", "acceptance criteria"} {
			if !strings.Contains(req.SystemAppend, want) {
				t.Errorf("orchestrator brief missing %q: %s", want, req.SystemAppend)
			}
		}
		return &adapter.RunResult{ExternalID: "test"}, nil
	})
	if _, err := c.SendPrompt(context.Background(), sess.ID, prompt); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("orchestrator adapter was not called")
	}
	worker := c.buildWorkerSystemBrief(context.Background(), sess.ProjectID, "codex", "", 2048)
	for _, forbidden := range []string{"fleet_recommend_agent", "fleet_delegate"} {
		if strings.Contains(worker, forbidden) {
			t.Errorf("worker received orchestrator guidance %q: %s", forbidden, worker)
		}
	}
}
