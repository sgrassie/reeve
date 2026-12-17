package coordinator

import (
	"context"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
)

// TestOrchestratorRunCarriesMergeApproval checks that every orchestrator turn
// tells its adapter whether workspace_merge would be queued for approval, and
// that the brief describes the merge tool to match.
func TestOrchestratorRunCarriesMergeApproval(t *testing.T) {
	for _, required := range []bool{true, false} {
		coord, _, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
		coord.cfg.Daemon.RequireMergeApproval = &required

		var got adapter.RunRequest
		coord.RegisterAdapter(adapter.NewMock("claude", "claude-sub", func(_ context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
			got = req
			return &adapter.RunResult{FinalOutput: "ok"}, nil
		}))
		if _, err := coord.SendPrompt(context.Background(), sess.ID, "turn"); err != nil {
			t.Fatal(err)
		}
		if got.MergeNeedsApproval != required {
			t.Errorf("require_merge_approval=%v: MergeNeedsApproval = %v", required, got.MergeNeedsApproval)
		}
		queues := strings.Contains(got.SystemAppend, "queues the merge for the user's approval")
		fallback := strings.Contains(got.SystemAppend, "tell the user so they can merge")
		if queues != required || fallback == required {
			t.Errorf("require_merge_approval=%v: brief does not match:\n%s", required, got.SystemAppend)
		}
	}
}
