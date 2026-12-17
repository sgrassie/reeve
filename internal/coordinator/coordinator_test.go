package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@local",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@local",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# reeve-test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "init")
	return dir
}

// handlerTransport runs the HTTP protocol handlers without opening a test port.
type handlerTransport struct{ handler http.Handler }

func (h handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func TestDelegationOverScopedHTTPMCP(t *testing.T) {
	const workerModel = "review-cli-default"
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	endpoint := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected model request %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Model != "qwen-test" || len(in.Messages) != 1 {
			t.Errorf("unexpected model payload: %+v (err: %v)", in, err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if !strings.Contains(in.Messages[0].Content, "reeve-test") {
			t.Error("missing attached workspace file")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Endpoint review"}}],"usage":{"prompt_tokens":12,"completion_tokens":3}}`))
	})

	cfg := config.Default()
	workerConfig := cfg.Agents["claude"]
	workerConfig.DefaultModel = workerModel
	cfg.Agents["claude"] = workerConfig
	cfg.Daemon.WorktreeRoot = t.TempDir()
	cfg.Models = map[string]config.ModelConfig{
		"local-review": {
			BaseURL: "http://llama.test/v1",
			Model:   "qwen-test",
			Pool:    "local-llama",
			Kind:    config.ModelKindLlamaServer,
		},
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
	bus := events.NewBus(st)
	orch := adapter.NewMock("codex", "", nil)
	worker := adapter.NewMock("claude", "", nil)
	modelClient := models.NewClient(cfg, qe).WithHTTPClient(&http.Client{Transport: handlerTransport{endpoint}})
	coord := New(cfg, st, gitwt.NewManager(st, cfg.Daemon.WorktreeRoot), bus, qe, modelClient, map[string]adapter.AgentAdapter{
		"codex": orch, "claude": worker,
	})
	coord.SetMCPBaseURL("http://daemon.test/mcp")

	connect := func(ctx context.Context, req adapter.RunRequest) (*mcp.ClientSession, error) {
		client := mcp.NewClient(&mcp.Implementation{Name: req.Role, Version: "1"}, nil)
		return client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:             req.MCPURL,
			HTTPClient:           &http.Client{Transport: handlerTransport{coord.MCPServer()}},
			DisableStandaloneSSE: true,
		}, nil)
	}
	call := func(ctx context.Context, sess *mcp.ClientSession, name string, args map[string]any, out any) error {
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			return fmt.Errorf("call %s: %w", name, err)
		}
		if res.IsError {
			return fmt.Errorf("call %s: %v", name, res.Content[0].(*mcp.TextContent).Text)
		}
		return json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), out)
	}
	complete := func(ctx context.Context, sess *mcp.ClientSession) (models.CompleteResponse, error) {
		var response models.CompleteResponse
		err := call(ctx, sess, "model_complete", map[string]any{
			"model": "local-review", "prompt": "Review README", "context_files": []string{"README.md"},
		}, &response)
		return response, err
	}
	worker.SetHandler(func(ctx context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		if req.Model != workerModel {
			return nil, fmt.Errorf("worker received model %q, want %q", req.Model, workerModel)
		}
		if !strings.Contains(req.SystemAppend, "model_complete") {
			return nil, fmt.Errorf("worker brief is missing endpoint guidance")
		}
		sess, err := connect(ctx, req)
		if err != nil {
			return nil, err
		}
		defer sess.Close()
		var listed []models.ModelInfo
		if err := call(ctx, sess, "model_list", map[string]any{}, &listed); err != nil {
			return nil, err
		}
		if len(listed) != 1 || listed[0].Alias != "local-review" {
			return nil, fmt.Errorf("unexpected model catalogue: %+v", listed)
		}
		response, err := complete(ctx, sess)
		if err != nil {
			return nil, err
		}
		return &adapter.RunResult{ExternalID: "test-worker", FinalOutput: "Worker: " + response.Content}, nil
	})

	repo := initRepo(t)
	proj, otherSession, err := coord.CreateSession(ctx, repo, "Other session", "codex", "")
	if err != nil {
		t.Fatal(err)
	}
	mainWS, err := st.GetWorkspaceByName(ctx, proj.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	otherRun, err := st.CreateRun(ctx, &store.Run{SessionID: otherSession.ID, WorkspaceID: mainWS.ID, AgentID: "claude", Role: store.RoleWorker, Status: store.RunCompleted})
	if err != nil {
		t.Fatal(err)
	}
	orch.SetHandler(func(ctx context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		if req.SafetyTier != config.SafetyReadOnly || !strings.Contains(req.SystemAppend, "Collect delegated output") {
			return nil, fmt.Errorf("unexpected orchestrator request safety or brief")
		}
		sess, err := connect(ctx, req)
		if err != nil {
			return nil, err
		}
		defer sess.Close()
		for _, tc := range []struct {
			tool string
			args map[string]any
			want string
		}{
			{"fleet_task_status", map[string]any{"run_id": otherRun.ID}, "not found"},
			{"fleet_message_worker", map[string]any{"run_id": otherRun.ID, "message": "edit"}, "not found"},
			{"fleet_cancel", map[string]any{"run_id": otherRun.ID}, "not found"},
			{"fleet_delegate", map[string]any{"agent": "claude", "prompt": "Edit", "safety_tier": "full"}, "default_safety=full"},
			{"fleet_delegate", map[string]any{"agent": "claude", "prompt": "Edit", "workspace_mode": "reuse_worktree", "workspace_name": "main"}, "separate worktree"},
			{"fleet_handoff", map[string]any{"to_agent": "claude", "instruction": "Edit", "workspace_name": "main"}, "separate worktree"},
		} {
			var result map[string]any
			if err := call(ctx, sess, tc.tool, tc.args, &result); err == nil || !strings.Contains(err.Error(), tc.want) {
				return nil, fmt.Errorf("expected %s rejection containing %q, got %v", tc.tool, tc.want, err)
			}
		}
		var delegated map[string]string
		err = call(ctx, sess, "fleet_delegate", map[string]any{
			"agent": "claude", "prompt": "Review this project", "workspace_name": "review",
		}, &delegated)
		if err != nil || delegated["status"] != store.RunCompleted {
			return nil, fmt.Errorf("delegation: %v (%v)", delegated, err)
		}
		var followUp map[string]string
		err = call(ctx, sess, "fleet_message_worker", map[string]any{
			"run_id": delegated["run_id"], "message": "Check your findings",
		}, &followUp)
		if err != nil || followUp["status"] != store.RunCompleted {
			return nil, fmt.Errorf("follow-up: %v (%v)", followUp, err)
		}
		var handoff map[string]string
		err = call(ctx, sess, "fleet_handoff", map[string]any{
			"workspace_name": delegated["workspace_name"], "to_agent": "claude", "instruction": "Review handoff",
		}, &handoff)
		if err != nil || handoff["status"] != store.RunCompleted {
			return nil, fmt.Errorf("handoff: %v (%v)", handoff, err)
		}
		response, err := complete(ctx, sess)
		if err != nil {
			return nil, err
		}
		return &adapter.RunResult{FinalOutput: followUp["output"] + " / Orchestrator: " + response.Content}, nil
	})
	_, sess, err := coord.CreateSession(ctx, repo, "Review", "codex", "")
	if err != nil {
		t.Fatal(err)
	}
	run, err := coord.SendPrompt(ctx, sess.ID, "Collect reviews")
	if err != nil {
		t.Fatal(err)
	}
	if run.FinalOutput != "Worker: Endpoint review / Orchestrator: Endpoint review" {
		t.Fatalf("unexpected synthesised output: %q", run.FinalOutput)
	}
	runs, err := st.ListRunsBySession(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]*store.Run, len(runs))
	for _, child := range runs {
		byID[child.ID] = child
		if child.Role == store.RoleWorker && child.Model != workerModel {
			t.Fatalf("worker run %s recorded model %q, want %q", child.ID, child.Model, workerModel)
		}
	}
	callsByParentRole := map[string]int{}
	for _, child := range runs {
		if child.Role != store.RoleModelCall {
			continue
		}
		parent := byID[child.ParentRunID]
		if parent == nil || child.WorkspaceID != parent.WorkspaceID || child.FinalOutput != "Endpoint review" || child.Model != "qwen-test" ||
			child.AgentID != "model:local-review" || child.Status != store.RunCompleted {
			t.Fatalf("unexpected model run: %+v", child)
		}
		callsByParentRole[parent.Role]++
		events, err := st.ListRunEvents(ctx, child.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 3 || events[0].Kind != "status" || events[1].Kind != "text" || events[2].Kind != "status" {
			t.Fatalf("unexpected events for model run %s: %+v", child.ID, events)
		}
		var payload map[string]string
		if err := json.Unmarshal([]byte(events[2].PayloadJSON), &payload); err != nil {
			t.Fatal(err)
		}
		if payload["status"] != store.RunCompleted || payload["role"] != child.Role || payload["parent_run_id"] != parent.ID {
			t.Fatalf("unexpected terminal event: %+v", payload)
		}
	}
	if len(runs) != 8 || callsByParentRole[store.RoleOrchestrator] != 1 || callsByParentRole[store.RoleWorker] != 3 {
		t.Fatalf("expected 1 orchestrator, 3 workers and 4 linked model calls, got %d runs, calls by parent role %+v", len(runs), callsByParentRole)
	}
}

func TestWorkerFollowUpRequiresCurrentFullSafetyApproval(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	gitMgr := gitwt.NewManager(st, t.TempDir())
	worker := adapter.NewMock("claude", "", nil)
	coord := New(cfg, st, gitMgr, events.NewBus(st), quota.NewEngine(st), nil, map[string]adapter.AgentAdapter{"claude": worker})
	proj, sess, err := coord.CreateSession(ctx, initRepo(t), "Review", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := gitMgr.CreateWorktree(ctx, proj, "wt/review")
	if err != nil {
		t.Fatal(err)
	}
	previous, err := st.CreateRun(ctx, &store.Run{
		SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "claude",
		Role: store.RoleWorker, SafetyTier: config.SafetyFull, Status: store.RunCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, Role: store.RoleOrchestrator}
	if _, err := coord.MessageWorker(ctx, scope, previous.ID, "Continue"); err == nil || !strings.Contains(err.Error(), "default_safety=full") {
		t.Fatalf("expected rejection of obsolete full safety permission, got %v", err)
	}
	runs, err := st.ListRunsBySession(ctx, sess.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("unexpected runs after rejected follow-up: %v (%v)", runs, err)
	}
}

func callScopedMCP(t *testing.T, coord *Coordinator, tok, tool string, args map[string]any) map[string]any {
	t.Helper()
	srv, ok := coord.MCPServer().ScopedServer(tok)
	if !ok {
		t.Fatalf("missing scoped MCP server for token %s", tok)
	}
	t1, t2 := mcp.NewInMemoryTransports()
	ctx := context.Background()
	go func() { _ = srv.Run(ctx, t1) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "mock-agent", Version: "0.1"}, nil)
	sess, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("connect mcp: %v", err)
	}
	defer sess.Close()
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool %s: %v", tool, err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal %s result: %v", tool, err)
	}
	return out
}

// TestEndToEndOrchestrationHandoffAndMergeApproval verifies the core Reeve workflow:
//  1. Antigravity acts as orchestrator and delegates a worktree task to Claude.
//  2. Claude edits a file in the worktree and writes a draft memory note via MCP.
//  3. Orchestrator hands that SAME worktree over to Codex, which receives the Handoff Packet,
//     sees Claude's file, appends tests, and finishes.
//  4. Orchestrator requests workspace_merge -> queued for approval because require_merge_approval=true.
//  5. User approves merge -> combined Claude + Codex changes land cleanly on main.
//  6. User switches orchestrator from Antigravity to Codex mid-session.
func TestEndToEndOrchestrationHandoffAndMergeApproval(t *testing.T) {
	ctx := context.Background()
	repoDir := initRepo(t)
	wtRoot := t.TempDir()

	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = wtRoot

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	qe := quota.NewEngine(st)
	if err := qe.SyncConfigPools(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(st)
	gitMgr := gitwt.NewManager(st, wtRoot)
	modelClient := models.NewClient(cfg, qe)

	agyMock := adapter.NewMock("agy", "agy-sub", nil)
	claudeMock := adapter.NewMock("claude", "claude-sub", nil)
	codexMock := adapter.NewMock("codex", "codex-sub", nil)

	coord := New(cfg, st, gitMgr, bus, qe, modelClient, map[string]adapter.AgentAdapter{
		"agy":    agyMock,
		"claude": claudeMock,
		"codex":  codexMock,
	})

	// Worker 1 (Claude): writes feature.go and records a draft memory entry via MCP.
	claudeMock.SetHandler(func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		if err := os.WriteFile(filepath.Join(req.WorkDir, "feature.go"), []byte("package demo\nfunc Add(a, b int) int { return a + b }\n"), 0o644); err != nil {
			return nil, err
		}
		callScopedMCP(t, coord, req.MCPToken, "memory_put", map[string]any{
			"topic_key": "feature/add",
			"kind":      "decision",
			"content":   "Implemented Add(a, b) in feature.go",
		})
		return &adapter.RunResult{
			ExternalID:  "claude-ext-1",
			FinalOutput: "Implemented feature.go",
			Usage:       adapter.UsageDelta{InputTokens: 600, OutputTokens: 200},
		}, nil
	})

	// Worker 2 (Codex): picks up in the SAME worktree, verifies handoff packet + Claude's file, adds test file.
	codexMock.SetHandler(func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		if !strings.Contains(req.SystemAppend, "Worktree Handoff Context") {
			t.Fatalf("expected Handoff Packet in Codex system brief, got:\n%s", req.SystemAppend)
		}
		data, err := os.ReadFile(filepath.Join(req.WorkDir, "feature.go"))
		if err != nil || !strings.Contains(string(data), "func Add") {
			t.Fatalf("expected Claude's feature.go in shared worktree, err=%v", err)
		}
		if err := os.WriteFile(filepath.Join(req.WorkDir, "feature_test.go"), []byte("package demo\n// tests by codex\n"), 0o644); err != nil {
			return nil, err
		}
		return &adapter.RunResult{
			ExternalID:  "codex-ext-1",
			FinalOutput: "Added feature_test.go on top of Claude's work",
			Usage:       adapter.UsageDelta{InputTokens: 400, OutputTokens: 150},
		}, nil
	})

	// Orchestrator (Antigravity): delegates to Claude, hands off same worktree to Codex, requests merge.
	var queuedMergeID string
	agyMock.SetHandler(func(ctx context.Context, req adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		delRes := callScopedMCP(t, coord, req.MCPToken, "fleet_delegate", map[string]any{
			"agent":          "claude",
			"prompt":         "Implement Add function",
			"workspace_mode": "new_worktree",
			"workspace_name": "wt/add-feature",
		})
		if delRes["status"] != store.RunCompleted {
			t.Fatalf("claude delegate failed: %+v", delRes)
		}

		hoRes := callScopedMCP(t, coord, req.MCPToken, "fleet_handoff", map[string]any{
			"workspace_name": "wt/add-feature",
			"to_agent":       "codex",
			"instruction":    "Write unit tests for Claude's Add function",
		})
		if hoRes["status"] != store.RunCompleted {
			t.Fatalf("codex handoff failed: %+v", hoRes)
		}

		mrgRes := callScopedMCP(t, coord, req.MCPToken, "workspace_merge", map[string]any{
			"workspace_name": "wt/add-feature",
			"strategy":       "squash",
		})
		if mrgRes["status"] != "pending_approval" {
			t.Fatalf("expected pending_approval with require_merge_approval=true, got %+v", mrgRes)
		}
		queuedMergeID = mrgRes["merge_id"].(string)

		return &adapter.RunResult{
			ExternalID:  "agy-ext-1",
			FinalOutput: "Claude implemented feature.go, Codex added tests, merge queued for approval.",
			Usage:       adapter.UsageDelta{InputTokens: 900, OutputTokens: 300, ThinkingTokens: 100},
		}, nil
	})

	proj, sess, err := coord.CreateSession(ctx, repoDir, "Add Feature", "agy", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	run, err := coord.SendPrompt(ctx, sess.ID, "Build Add feature with tests")
	if err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	if run.Status != store.RunCompleted || queuedMergeID == "" {
		t.Fatalf("unexpected orchestrator run: %+v, mergeID=%q", run, queuedMergeID)
	}

	// Verify user merge approval lands both Claude's and Codex's files on main.
	if _, err := coord.ApproveMerge(ctx, queuedMergeID); err != nil {
		t.Fatalf("ApproveMerge: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "feature.go")); err != nil {
		t.Fatalf("feature.go missing on main after merge: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "feature_test.go")); err != nil {
		t.Fatalf("feature_test.go missing on main after merge: %v", err)
	}

	// Verify shared memory recorded Claude's draft note.
	entries, err := st.ListMemory(ctx, proj.ID, "", "", store.MemoryStatusDraft, 10)
	if err != nil || len(entries) != 1 || entries[0].AuthorAgent != "claude" {
		t.Fatalf("expected 1 draft memory by claude, got %+v (err=%v)", entries, err)
	}

	// Verify all three pools tracked usage independently.
	summary, err := qe.Summary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byPool := map[string]int64{}
	for _, ps := range summary {
		if w, ok := ps.Windows["5h"]; ok {
			byPool[ps.Pool.ID] = w.Usage.TotalTokens
		}
	}
	if byPool["agy-sub"] != 1300 || byPool["claude-sub"] != 800 || byPool["codex-sub"] != 550 {
		t.Fatalf("unexpected pool usage totals: %+v", byPool)
	}

	// Verify switching primary orchestrator mid-session works cleanly.
	switched, err := coord.SwitchOrchestrator(ctx, sess.ID, "codex", "")
	if err != nil {
		t.Fatalf("SwitchOrchestrator: %v", err)
	}
	if switched.OrchestratorAgent != "codex" || switched.OrchestratorExtID != "" {
		t.Fatalf("unexpected switched session: %+v", switched)
	}

	// Cancellation must leave the worktree locked while the CLI tears down.
	started := make(chan struct{})
	cancelSeen := make(chan struct{})
	exiting := make(chan struct{})
	exitAllowed := false
	defer func() {
		if !exitAllowed {
			close(exiting)
		}
	}()
	claudeMock.SetHandler(func(ctx context.Context, _ adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		close(started)
		<-ctx.Done()
		close(cancelSeen)
		<-exiting
		return nil, ctx.Err()
	})
	subID, updates := bus.Subscribe(16)
	defer bus.Unsubscribe(subID)
	cancelScope := mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, RunID: run.ID, Role: store.RoleOrchestrator}
	out, err := coord.Delegate(ctx, cancelScope, mcpserver.DelegateInput{
		Agent: "claude", Prompt: "Long task", WorkspaceName: "wt/cancel", Async: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	delegatedRunID := out.(map[string]any)["run_id"].(string)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatalf("worker %s did not start", delegatedRunID)
	}
	if _, err := coord.Delegate(ctx, cancelScope, mcpserver.DelegateInput{
		Agent: "claude", Prompt: "Conflicting task", WorkspaceName: "wt/cancel", WorkspaceMode: "reuse_worktree",
	}); !errors.Is(err, store.ErrWorkspaceLock) {
		t.Fatalf("expected workspace lock conflict, got %v", err)
	}
	active, err := st.GetRun(ctx, delegatedRunID)
	if err != nil {
		t.Fatal(err)
	}
	workspaceRuns, err := st.ListRunsByWorkspace(ctx, active.WorkspaceID, 5)
	if err != nil || len(workspaceRuns) != 2 || workspaceRuns[0].Status != store.RunFailed {
		t.Fatalf("expected a persisted lock failure, got %v (%v)", workspaceRuns, err)
	}
	failureEvents, err := st.ListRunEvents(ctx, workspaceRuns[0].ID, 0)
	if err != nil || len(failureEvents) != 2 || failureEvents[1].Kind != "status" ||
		!strings.Contains(failureEvents[1].PayloadJSON, `"status":"failed"`) {
		t.Fatalf("expected a terminal status event for lock failure, got %v (%v)", failureEvents, err)
	}
	if err := coord.CancelRun(ctx, delegatedRunID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cancelSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not receive cancellation")
	}
	ws, err := st.GetWorkspaceByName(ctx, proj.ID, "wt/cancel")
	if err != nil || ws.LockRunID != delegatedRunID {
		t.Fatalf("worker lock released before exit: %+v (%v)", ws, err)
	}
	close(exiting)
	exitAllowed = true
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case event := <-updates:
			if event.RunID != delegatedRunID || event.Type != "run.status" ||
				event.Payload.(map[string]any)["status"] != store.RunCancelled {
				continue
			}
			ws, err := st.GetWorkspaceByName(ctx, proj.ID, "wt/cancel")
			if err != nil || ws.LockRunID != "" {
				t.Fatalf("worker lock remained after teardown: %+v (%v)", ws, err)
			}
			return
		case <-timeout.C:
			t.Fatal("worker did not finish cancellation")
		}
	}
}

func TestCoordinatorTracksLastActiveProject(t *testing.T) {
	ctx := context.Background()
	repoA := initRepo(t)
	repoB := initRepo(t)

	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	qe := quota.NewEngine(st)
	bus := events.NewBus(st)
	gitMgr := gitwt.NewManager(st, cfg.Daemon.WorktreeRoot)
	modelClient := models.NewClient(cfg, qe)
	coord := New(cfg, st, gitMgr, bus, qe, modelClient, map[string]adapter.AgentAdapter{
		"claude": adapter.NewMock("claude", "claude-sub", nil),
		"codex":  adapter.NewMock("codex", "codex-sub", nil),
	})

	if id, err := coord.LastActiveProjectID(ctx); err != nil || id != "" {
		t.Fatalf("expected empty initial last active project, got %q (err=%v)", id, err)
	}

	projA, _, err := coord.EnsureProject(ctx, repoA, "claude")
	if err != nil {
		t.Fatalf("EnsureProject A: %v", err)
	}
	if id, err := coord.LastActiveProjectID(ctx); err != nil || id != projA.ID {
		t.Fatalf("expected last active %q after EnsureProject A, got %q (err=%v)", projA.ID, id, err)
	}

	projB, sessB, err := coord.CreateSession(ctx, repoB, "B session", "claude", "")
	if err != nil {
		t.Fatalf("CreateSession B: %v", err)
	}
	if id, err := coord.LastActiveProjectID(ctx); err != nil || id != projB.ID {
		t.Fatalf("expected last active %q after CreateSession B, got %q (err=%v)", projB.ID, id, err)
	}

	// Explicit switch back to project A.
	got, err := coord.SetActiveProject(ctx, projA.ID)
	if err != nil {
		t.Fatalf("SetActiveProject A: %v", err)
	}
	if got.ID != projA.ID {
		t.Fatalf("expected project %q, got %q", projA.ID, got.ID)
	}
	if id, err := coord.LastActiveProjectID(ctx); err != nil || id != projA.ID {
		t.Fatalf("expected last active %q after SetActiveProject A, got %q (err=%v)", projA.ID, id, err)
	}

	// Switching orchestrator on project B's session marks project B active.
	if _, err := coord.SwitchOrchestrator(ctx, sessB.ID, "codex", ""); err != nil {
		t.Fatalf("SwitchOrchestrator B: %v", err)
	}
	if id, err := coord.LastActiveProjectID(ctx); err != nil || id != projB.ID {
		t.Fatalf("expected last active %q after SwitchOrchestrator B, got %q (err=%v)", projB.ID, id, err)
	}

	// Setting an unknown project ID returns store.ErrNotFound.
	if _, err := coord.SetActiveProject(ctx, "proj_nonexistent"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unknown project, got %v", err)
	}
}
