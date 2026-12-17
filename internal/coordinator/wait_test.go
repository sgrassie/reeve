package coordinator

import (
	"context"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

type waitResult struct {
	TimedOut bool `json:"timed_out"`
	Runs     []struct {
		RunID  string `json:"run_id"`
		Status string `json:"status"`
		Output string `json:"output"`
		Error  string `json:"error"`
	} `json:"runs"`
}

func decodeWait(t *testing.T, v any) waitResult {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("unexpected result type %T", v)
	}
	out := waitResult{TimedOut: m["timed_out"].(bool)}
	for _, e := range m["runs"].([]map[string]any) {
		out.Runs = append(out.Runs, struct {
			RunID  string `json:"run_id"`
			Status string `json:"status"`
			Output string `json:"output"`
			Error  string `json:"error"`
		}{e["run_id"].(string), e["status"].(string), e["output"].(string), e["error"].(string)})
	}
	return out
}

func delegateReadOnly(t *testing.T, coord *Coordinator, proj *store.Project, sess *store.Session) string {
	t.Helper()
	res, err := coord.Delegate(context.Background(), mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator},
		mcpserver.DelegateInput{Agent: "codex", Prompt: "read", WorkspaceMode: "read_only", Async: true})
	if err != nil {
		t.Fatal(err)
	}
	return res.(map[string]any)["run_id"].(string)
}

func TestWaitRunsReturnsOnCompletion(t *testing.T) {
	release := make(chan struct{})
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return &adapter.RunResult{FinalOutput: "done"}, nil
	})
	coord, proj, sess := newTestCoordinator(t, 4, worker)
	a := delegateReadOnly(t, coord, proj, sess)
	b := delegateReadOnly(t, coord, proj, sess)
	go func() {
		time.Sleep(100 * time.Millisecond)
		close(release)
	}()
	res, err := coord.WaitRuns(context.Background(), []string{a, b}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got := decodeWait(t, res)
	if got.TimedOut || len(got.Runs) != 2 {
		t.Fatalf("unexpected result: %+v", got)
	}
	for i, id := range []string{a, b} {
		if got.Runs[i].RunID != id || got.Runs[i].Status != store.RunCompleted || got.Runs[i].Output != "done" {
			t.Fatalf("run %d: %+v", i, got.Runs[i])
		}
	}
}

func TestWaitRunsTimesOut(t *testing.T) {
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		<-ctx.Done()
		return &adapter.RunResult{}, nil
	})
	coord, proj, sess := newTestCoordinator(t, 2, worker)
	id := delegateReadOnly(t, coord, proj, sess)
	t.Cleanup(func() { _ = coord.CancelRun(context.Background(), id) })
	waitFor(t, func() bool {
		r, err := coord.Store().GetRun(context.Background(), id)
		return err == nil && r.Status == store.RunRunning
	})
	res, err := coord.WaitRuns(context.Background(), []string{id}, 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	got := decodeWait(t, res)
	if !got.TimedOut || len(got.Runs) != 1 || got.Runs[0].Status != store.RunRunning {
		t.Fatalf("unexpected result: %+v", got)
	}
}

func TestWaitRunsDeduplicates(t *testing.T) {
	worker := adapter.NewMock("codex", "codex-sub", func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		return &adapter.RunResult{FinalOutput: "ok"}, nil
	})
	coord, proj, sess := newTestCoordinator(t, 2, worker)
	id := delegateReadOnly(t, coord, proj, sess)
	res, err := coord.WaitRuns(context.Background(), []string{id, id}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeWait(t, res); len(got.Runs) != 1 || got.TimedOut {
		t.Fatalf("unexpected result: %+v", got)
	}
}
