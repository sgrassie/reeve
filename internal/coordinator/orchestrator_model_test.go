package coordinator

import (
	"context"
	"errors"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestOrchestratorModelSelection(t *testing.T) {
	ctx := t.Context()
	cfg := config.Default()
	claude := cfg.Agents["claude"]
	claude.DefaultModel = "configured-claude"
	cfg.Agents["claude"] = claude
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	qe := quota.NewEngine(st)
	if err := qe.SyncConfigPools(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	claudeMock := adapter.NewMock("claude", "claude-sub", nil)
	codexMock := adapter.NewMock("codex", "codex-sub", nil)
	coord := New(cfg, st, gitwt.NewManager(st, t.TempDir()), events.NewBus(st), qe, models.NewClient(cfg, qe), map[string]adapter.AgentAdapter{
		"claude": claudeMock,
		"codex":  codexMock,
	})
	_, sess, err := coord.CreateSession(ctx, initRepo(t), "Model test", "claude", "  custom-claude  ")
	if err != nil {
		t.Fatal(err)
	}
	if sess.OrchestratorModel != "custom-claude" {
		t.Fatalf("session model = %q", sess.OrchestratorModel)
	}

	for _, tc := range []struct {
		name       string
		agent      *adapter.MockAdapter
		change     bool
		selection  string
		wantModel  string
		wantResume string
	}{
		{name: "first turn", agent: claudeMock, wantModel: "custom-claude"},
		{name: "resumed turn", agent: claudeMock, wantModel: "custom-claude", wantResume: "claude-native"},
		{name: "same agent custom model", agent: claudeMock, change: true, selection: "custom-other", wantModel: "custom-other", wantResume: "claude-native"},
		{name: "clear to configured default", agent: claudeMock, change: true, wantModel: "configured-claude", wantResume: "claude-native"},
		{name: "different agent custom model", agent: codexMock, change: true, selection: "custom-codex", wantModel: "custom-codex"},
		{name: "clear to CLI default", agent: codexMock, change: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.change {
				updated, err := coord.SwitchOrchestrator(ctx, sess.ID, tc.agent.ID(), tc.selection)
				if err != nil || updated.OrchestratorModel != tc.selection || updated.OrchestratorExtID != tc.wantResume {
					t.Fatalf("switch returned %+v, err = %v", updated, err)
				}
			}
			var gotReq adapter.RunRequest
			tc.agent.SetHandler(func(_ context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
				gotReq = req
				if _, err := coord.SwitchOrchestrator(ctx, sess.ID, tc.agent.ID(), "new-model"); !errors.Is(err, ErrSessionBusy) {
					t.Errorf("switch while running returned %v", err)
				}
				return &adapter.RunResult{ExternalID: tc.agent.ID() + "-native"}, nil
			})
			run, err := coord.SendPrompt(ctx, sess.ID, "Do a turn")
			if err != nil || run.Model != tc.wantModel || gotReq.Model != tc.wantModel || gotReq.ResumeExternalID != tc.wantResume {
				t.Fatalf("turn returned %+v with err %v, sent model %q and resume ID %q", run, err, gotReq.Model, gotReq.ResumeExternalID)
			}
		})
	}
}
