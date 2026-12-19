package coordinator

import (
	"context"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func newReportedModelCoordinator(t *testing.T, defaultModel string) (*Coordinator, *store.Store, *adapter.MockAdapter) {
	t.Helper()
	cfg := config.Default()
	claude := cfg.Agents["claude"]
	claude.DefaultModel = defaultModel
	cfg.Agents["claude"] = claude
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	qe := quota.NewEngine(st)
	if err := qe.SyncConfigPools(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	mock := adapter.NewMock("claude", "claude-sub", func(_ context.Context, _ adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		emit(adapter.StreamEvent{Kind: "model", Model: "claude-sonnet-5-5"})
		return &adapter.RunResult{FinalOutput: "done", Model: "claude-sonnet-5-5"}, nil
	})
	coord := New(cfg, st, gitwt.NewManager(st, t.TempDir()), events.NewBus(st), qe, models.NewClient(cfg, qe), map[string]adapter.AgentAdapter{"claude": mock})
	return coord, st, mock
}

func TestRunRecordsModelReportedByCLIWhenNoneWasChosen(t *testing.T) {
	ctx := t.Context()
	coord, st, _ := newReportedModelCoordinator(t, "")
	_, sess, err := coord.CreateSession(ctx, initRepo(t), "Reported model", "claude", "")
	if err != nil {
		t.Fatal(err)
	}

	run, err := coord.SendPrompt(ctx, sess.ID, "Do a turn")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Model != "claude-sonnet-5-5" {
		t.Fatalf("stored model = %q, want the CLI-reported model", stored.Model)
	}
}

func TestRunKeepsChosenModelWhenCLIReportsAnother(t *testing.T) {
	ctx := t.Context()
	coord, st, _ := newReportedModelCoordinator(t, "sonnet")
	_, sess, err := coord.CreateSession(ctx, initRepo(t), "Chosen model", "claude", "")
	if err != nil {
		t.Fatal(err)
	}

	run, err := coord.SendPrompt(ctx, sess.ID, "Do a turn")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Model != "sonnet" {
		t.Fatalf("stored model = %q, want the chosen alias", stored.Model)
	}
}

// An adapter that only reports the model in its result (no stream event)
// still gets it recorded.
func TestRunRecordsModelFromTheResultWithoutAStreamEvent(t *testing.T) {
	ctx := t.Context()
	coord, st, mock := newReportedModelCoordinator(t, "")
	mock.SetHandler(func(context.Context, adapter.RunRequest, func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		return &adapter.RunResult{FinalOutput: "done", Model: "claude-haiku-5-5"}, nil
	})
	_, sess, err := coord.CreateSession(ctx, initRepo(t), "Result model", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	run, err := coord.SendPrompt(ctx, sess.ID, "Do a turn")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Model != "claude-haiku-5-5" {
		t.Fatalf("stored model = %q, want the result's model", stored.Model)
	}
}
