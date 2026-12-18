//go:build smoke

package coordinator

import (
	"cmp"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

// TestSmokeLocalWorker drives a real llama-server through the real OpenCode
// CLI as a declared local worker. It spends no subscription tokens.
//
//	REEVE_SMOKE_LOCAL_URL     llama-server root (default http://127.0.0.1:8080)
//	REEVE_SMOKE_LOCAL_MODEL   model name sent to the server (default qwen4)
//	REEVE_SMOKE_WORKER_MODEL  OpenCode model string (default llamacpp/qwen4)
func TestSmokeLocalWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	workerModel := cmp.Or(os.Getenv("REEVE_SMOKE_WORKER_MODEL"), "llamacpp/qwen4")

	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	m := cfg.Models["local-llama"]
	m.BaseURL = cmp.Or(os.Getenv("REEVE_SMOKE_LOCAL_URL"), "http://127.0.0.1:8080") + "/v1"
	m.Model = cmp.Or(os.Getenv("REEVE_SMOKE_LOCAL_MODEL"), "qwen4")
	m.WorkerAgent, m.WorkerModel = "opencode", workerModel
	cfg.Models["local-llama"] = m
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	opencode := adapter.NewOpenCode(cfg.Agents["opencode"])
	if !opencode.Health(ctx).Installed {
		t.Skip("opencode binary not installed")
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	qe := quota.NewEngine(st)
	if err := qe.SyncConfigPools(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	modelClient := models.NewClient(cfg, qe)
	if !modelClient.Healthy(ctx, "local-llama") {
		t.Skip("llama-server not reachable")
	}
	c := New(cfg, st, gitwt.NewManager(st, cfg.Daemon.WorktreeRoot), events.NewBus(st), qe, modelClient,
		map[string]adapter.AgentAdapter{"claude": adapter.NewMock("claude", "claude-sub", nil), "opencode": opencode})
	mcpHTTP := httptest.NewServer(c.MCPServer())
	defer mcpHTTP.Close()
	c.SetMCPBaseURL(mcpHTTP.URL + "/mcp")
	c.ProbeQuotas(ctx)

	proj, sess, err := c.CreateSession(ctx, initRepo(t), "smoke", "claude", "")
	if err != nil {
		t.Fatal(err)
	}

	rec, err := c.RecommendAgent(ctx, proj.ID, "Implement a small helper function")
	if err != nil {
		t.Fatal(err)
	}
	if first := rec.Candidates[0]; first.AgentID != "opencode" || first.Model != workerModel || !first.Free {
		t.Fatalf("local worker not ranked first: %+v", rec.Candidates)
	}
	t.Logf("recommend: %+v; guidance: %s", rec.Candidates[0], rec.LocalGuidance)
	if brief := c.buildOrchestratorSystemBrief(ctx, sess); !strings.Contains(brief, "free") {
		t.Fatalf("orchestrator brief lacks the local economy section:\n%s", brief)
	}

	scope := mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator}
	start := time.Now()
	res, err := c.Delegate(ctx, scope, mcpserver.DelegateInput{
		Agent: "opencode", Model: workerModel, WorkspaceName: "smoke",
		Prompt: "Create a file named NOTES.md in the current directory containing exactly one line: local worker ok. Then list the tools you have whose names start with reeve, and report what you changed.",
	})
	if err != nil {
		t.Fatal(err)
	}
	out := res.(map[string]any)
	t.Logf("local worker finished in %s: status=%v\n%v", time.Since(start).Round(time.Second), out["status"], out["output"])
	if out["status"] != store.RunCompleted {
		t.Fatalf("local worker run did not complete: %+v", out)
	}
	ws, err := st.GetWorkspaceByName(ctx, proj.ID, "smoke")
	if err != nil {
		t.Fatal(err)
	}
	if notes, err := os.ReadFile(filepath.Join(ws.Path, "NOTES.md")); err != nil || !strings.Contains(string(notes), "local worker ok") {
		t.Fatalf("NOTES.md = %q, %v", notes, err)
	}
	since := time.Now().Add(-time.Hour)
	local, _ := st.SumUsageSince(ctx, "local-llama", since)
	paid, _ := st.SumUsageSince(ctx, "opencode-sub", since)
	t.Logf("usage: local-llama=%+v opencode-sub=%+v", local, paid)
	if local.OutputTokens == 0 || paid.EventCount != 0 {
		t.Fatalf("local worker usage was not booked to the local pool")
	}

	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(ws.Path, name), []byte("This file is named "+name+" and is about gardening.\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	scope.WorkspaceID, scope.RunID = ws.ID, out["run_id"].(string)
	mapped, err := c.MapModel(ctx, scope, mcpserver.MapInput{Model: "local-llama", Prompt: "In five words or fewer, what is this file about?", Files: []string{"a.txt", "b.txt", "c.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("model_map: %+v", mapped)
	if len(mapped.Results) != 3 || len(mapped.RemainingFiles) != 0 {
		t.Fatalf("model_map returned %d results, %d remaining", len(mapped.Results), len(mapped.RemainingFiles))
	}
	for _, r := range mapped.Results {
		if r.Error != "" || strings.TrimSpace(r.Content) == "" {
			t.Fatalf("model_map entry failed: %+v", r)
		}
	}
	offload, err := qe.OffloadWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(quota.FormatOffloadLine(offload["24h"], offload["7d"]))
}
