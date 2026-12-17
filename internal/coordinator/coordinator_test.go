package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stuart/mousagetes/internal/adapter"
	"github.com/stuart/mousagetes/internal/config"
	"github.com/stuart/mousagetes/internal/events"
	"github.com/stuart/mousagetes/internal/gitwt"
	"github.com/stuart/mousagetes/internal/models"
	"github.com/stuart/mousagetes/internal/quota"
	"github.com/stuart/mousagetes/internal/store"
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
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# mousagetes-test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "init")
	return dir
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

// TestEndToEndOrchestrationHandoffAndMergeApproval verifies the core Mousagetes workflow:
// 1. Antigravity acts as orchestrator and delegates a worktree task to Claude.
// 2. Claude edits a file in the worktree and writes a draft memory note via MCP.
// 3. Orchestrator hands that SAME worktree over to Codex, which receives the Handoff Packet,
//    sees Claude's file, appends tests, and finishes.
// 4. Orchestrator requests workspace_merge -> queued for approval because require_merge_approval=true.
// 5. User approves merge -> combined Claude + Codex changes land cleanly on main.
// 6. User switches orchestrator from Antigravity to Codex mid-session.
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
