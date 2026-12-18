package coordinator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

// mapFixture returns a coordinator with a fake local model and a worker run
// in a worktree holding the named files.
func mapFixture(t *testing.T, files ...string) (*Coordinator, *fakeLlama, mcpserver.RunScope) {
	t.Helper()
	ctx := context.Background()
	llama := newFakeLlama(t)
	c, proj, sess := newTestCoordinatorWith(t, 2, adapter.NewMock("codex", "codex-sub", nil), withLocalWorker(llama.URL))
	res, err := c.Delegate(ctx, orchScope(proj, sess), mcpserver.DelegateInput{Agent: "codex", Model: "gpt-paid", Prompt: "work", WorkspaceName: "map"})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := c.store.GetWorkspaceByName(ctx, proj.ID, "map")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(ws.Path, name), []byte("content of "+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return c, llama, mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, WorkspaceID: ws.ID,
		RunID: res.(map[string]any)["run_id"].(string), Role: store.RoleWorker}
}

func modelCallRuns(t *testing.T, c *Coordinator, scope mcpserver.RunScope) int {
	t.Helper()
	runs, err := c.store.ListRunsBySession(context.Background(), scope.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range runs {
		if r.Role == store.RoleModelCall && r.ParentRunID == scope.RunID {
			n++
		}
	}
	return n
}

func TestModelMapMixedFiles(t *testing.T) {
	c, llama, scope := mapFixture(t, "a.go", "c.go")
	res, err := c.MapModel(context.Background(), scope, mcpserver.MapInput{Model: "local-llama", Prompt: "summarise", Files: []string{"a.go", "missing.go", "c.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 3 || len(res.RemainingFiles) != 0 {
		t.Fatalf("result = %+v", res)
	}
	for i, want := range []string{"a.go", "missing.go", "c.go"} {
		if res.Results[i].File != want {
			t.Fatalf("results out of order: %+v", res.Results)
		}
	}
	if res.Results[0].Content != "local answer" || res.Results[2].Content != "local answer" || res.Results[0].Error != "" {
		t.Errorf("good files = %+v", res.Results)
	}
	if res.Results[1].Error == "" || res.Results[1].Content != "" {
		t.Errorf("missing file entry = %+v", res.Results[1])
	}
	if res.InputTokens != 20 || res.OutputTokens != 10 {
		t.Errorf("token totals = %d in, %d out; want 20 and 10", res.InputTokens, res.OutputTokens)
	}
	if got := llama.chats.Load(); got != 2 {
		t.Errorf("model requests = %d, want 2", got)
	}
	if got := modelCallRuns(t, c, scope); got != 3 {
		t.Errorf("model_call runs under the caller = %d, want one per attempted file", got)
	}
}

func TestModelMapDeadlineReturnsPartial(t *testing.T) {
	files := []string{"a.go", "b.go", "c.go", "d.go"}
	c, llama, scope := mapFixture(t, files...)
	llama.chatWait = 80 * time.Millisecond
	c.mapDeadline = 100 * time.Millisecond
	res, err := c.MapModel(context.Background(), scope, mcpserver.MapInput{Model: "local-llama", Prompt: "p", Files: files})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) == 0 || len(res.RemainingFiles) == 0 {
		t.Fatalf("want partial results and remaining files, got %+v", res)
	}
	var seen []string
	for _, r := range res.Results {
		if r.Error != "" {
			t.Errorf("a file cut off by the deadline was reported as failed: %+v", r)
		}
		seen = append(seen, r.File)
	}
	if !slices.Equal(append(seen, res.RemainingFiles...), files) {
		t.Fatalf("results %v + remaining %v != input", seen, res.RemainingFiles)
	}
}

func TestModelMapLimits(t *testing.T) {
	c, _, scope := mapFixture(t)
	many := make([]string, 41)
	for i := range many {
		many[i] = "f.go"
	}
	if _, err := c.MapModel(context.Background(), scope, mcpserver.MapInput{Model: "local-llama", Prompt: "p", Files: many}); err == nil || !strings.Contains(err.Error(), "at most 40 files") {
		t.Fatalf("41 files: %v", err)
	}
	if _, err := c.MapModel(context.Background(), scope, mcpserver.MapInput{Model: "local-llama", Prompt: "p"}); err == nil {
		t.Fatal("no files accepted")
	}
	if _, err := c.MapModel(context.Background(), scope, mcpserver.MapInput{Model: "nope", Prompt: "p", Files: []string{"a"}}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("unknown alias: %v", err)
	}
}

func TestModelMapCancelStopsLoop(t *testing.T) {
	files := []string{"a.go", "b.go", "c.go", "d.go"}
	c, llama, scope := mapFixture(t, files...)
	llama.chatWait = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		// No t.Fatal here: this goroutine may outlive the test.
		for deadline := time.Now().Add(5 * time.Second); llama.chats.Load() == 0 && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	if _, err := c.MapModel(ctx, scope, mcpserver.MapInput{Model: "local-llama", Prompt: "p", Files: files}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	time.Sleep(300 * time.Millisecond)
	if got := llama.chats.Load(); got != 1 {
		t.Fatalf("model requests after cancel = %d, want 1", got)
	}
}

// A file that cannot finish inside a whole call must become an error, or the
// caller would be told to retry it for ever.
func TestModelMapFirstFileTimeoutIsAnError(t *testing.T) {
	c, llama, scope := mapFixture(t, "slow.go", "b.go")
	llama.chatWait = 300 * time.Millisecond
	c.mapDeadline = 50 * time.Millisecond
	res, err := c.MapModel(context.Background(), scope, mcpserver.MapInput{Model: "local-llama", Prompt: "p", Files: []string{"slow.go", "b.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 || res.Results[0].File != "slow.go" || !strings.Contains(res.Results[0].Error, "timed out") {
		t.Fatalf("results = %+v, want slow.go reported as timed out", res.Results)
	}
	if !slices.Equal(res.RemainingFiles, []string{"b.go"}) {
		t.Fatalf("remaining = %v, want only the file not yet tried", res.RemainingFiles)
	}
}

func TestModelMapReportsOmittedFile(t *testing.T) {
	c, llama, scope := mapFixture(t, "a.go")
	ws, err := c.store.GetWorkspace(context.Background(), scope.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Path, "blob.bin"), []byte{0xff, 0x00, 0xfe, 0x00}, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := c.MapModel(context.Background(), scope, mcpserver.MapInput{Model: "local-llama", Prompt: "p", Files: []string{"blob.bin", "a.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Results[0].Error == "" || res.Results[0].Content != "" || res.Results[1].Error != "" {
		t.Fatalf("a binary file must be an error entry, not a model answer about nothing: %+v", res.Results)
	}
	if got := llama.chats.Load(); got != 1 {
		t.Fatalf("model requests = %d, want 1: a file that cannot be sent must not cost a model call", got)
	}
}
