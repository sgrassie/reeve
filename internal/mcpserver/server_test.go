package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/store"
)

type stubControlPlane struct{}

type recordingRecommendationPlane struct{ stubControlPlane }

func (recordingRecommendationPlane) RecommendFleetAgent(_ context.Context, projectID, prompt string) (any, error) {
	return map[string]string{"project_id": projectID, "prompt": prompt}, nil
}

func (stubControlPlane) ListModels() []models.ModelInfo { return nil }
func (stubControlPlane) CompleteModel(context.Context, RunScope, models.CompleteRequest) (*models.CompleteResponse, error) {
	return nil, nil
}
func (stubControlPlane) MapModel(context.Context, RunScope, MapInput) (*MapResult, error) {
	return nil, nil
}
func (stubControlPlane) ListAgents(context.Context) (any, error) { return nil, nil }
func (stubControlPlane) RecommendFleetAgent(context.Context, string, string) (any, error) {
	return nil, nil
}
func (stubControlPlane) Delegate(context.Context, RunScope, DelegateInput) (any, error) {
	return nil, nil
}
func (stubControlPlane) Handoff(context.Context, RunScope, HandoffInput) (any, error) {
	return nil, nil
}
func (stubControlPlane) TaskStatus(context.Context, string) (any, error) { return nil, nil }
func (stubControlPlane) MessageWorker(context.Context, RunScope, string, string) (any, error) {
	return nil, nil
}
func (stubControlPlane) CancelRun(context.Context, string) error { return nil }
func (stubControlPlane) ProjectSessions(context.Context, RunScope) ([]SessionSummary, error) {
	return nil, nil
}

func (stubControlPlane) StartProjectSession(context.Context, RunScope, StartSessionInput) (*StartedSession, error) {
	return nil, nil
}

func (stubControlPlane) MessageSession(context.Context, RunScope, string, string) (*StartedSession, error) {
	return nil, nil
}

func (stubControlPlane) ReadSession(context.Context, RunScope, string) (*SessionReadout, error) {
	return nil, nil
}

func (stubControlPlane) PutOutputFile(context.Context, RunScope, FilesPutInput) (*store.Output, error) {
	return nil, nil
}

func (stubControlPlane) ListOutputFiles(context.Context, RunScope) ([]*store.Output, error) {
	return nil, nil
}

func (stubControlPlane) ReadOutputFile(context.Context, RunScope, string) (*FileContent, error) {
	return nil, nil
}

func (stubControlPlane) UpdateChecklist(_ context.Context, scope RunScope, in ChecklistInput) (*store.Checklist, error) {
	return &store.Checklist{SessionID: scope.SessionID, Title: in.Title, Steps: in.Steps}, nil
}
func (stubControlPlane) AskUser(context.Context, RunScope, AskUserInput) (*store.Decision, error) {
	return &store.Decision{ID: "dec_stub", Status: store.DecisionOpen}, nil
}
func (stubControlPlane) ListWorkspaces(context.Context, string) ([]*store.Workspace, error) {
	return nil, nil
}
func (stubControlPlane) DiffWorkspace(context.Context, string, string, string) (string, string, error) {
	return "", "", nil
}
func (stubControlPlane) CheckpointWorkspace(context.Context, string, string, string, string) (*store.Checkpoint, error) {
	return nil, nil
}
func (stubControlPlane) RollbackWorkspace(context.Context, string, string, string) error { return nil }
func (stubControlPlane) MergeWorkspace(context.Context, string, string, string, string) (any, error) {
	return nil, nil
}

func connectInMemory(t *testing.T, srv *mcp.Server) *mcp.ClientSession {
	t.Helper()
	t1, t2 := mcp.NewInMemoryTransports()
	ctx := context.Background()
	go func() {
		_ = srv.Run(ctx, t1)
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.1"}, nil)
	sess, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func TestFleetRecommendAgentUsesTokenProject(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := New(st, recordingRecommendationPlane{})
	token := srv.RegisterRun(RunScope{ProjectID: "project-from-token", Role: store.RoleOrchestrator})
	scoped, _ := srv.ScopedServer(token)
	sess := connectInMemory(t, scoped)
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name: "fleet_recommend_agent", Arguments: map[string]any{"prompt": "Review parser"},
	})
	if err != nil || res.IsError {
		t.Fatalf("recommendation: %v, %v", res, err)
	}
	var result map[string]string
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &result); err != nil {
		t.Fatal(err)
	}
	if result["project_id"] != "project-from-token" || result["prompt"] != "Review parser" {
		t.Fatalf("unexpected recommendation scope: %v", result)
	}
}

func TestScopedMCPToolsAndMemoryGovernance(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	proj, _ := st.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	mcpSrv := New(st, stubControlPlane{})

	workerTok := mcpSrv.RegisterRun(RunScope{
		ProjectID: proj.ID,
		RunID:     "run_worker",
		AgentID:   "codex",
		Role:      store.RoleWorker,
	})
	orchTok := mcpSrv.RegisterRun(RunScope{
		ProjectID: proj.ID,
		RunID:     "run_orch",
		AgentID:   "claude",
		Role:      store.RoleOrchestrator,
	})

	// Invalid HTTP token must be rejected.
	req := httptest.NewRequest(http.MethodPost, "/mcp/invalid_token", nil)
	rec := httptest.NewRecorder()
	mcpSrv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid token, got %d", rec.Code)
	}

	// Bare /mcp/ with a bearer token resolves the same scoped handler.
	req = httptest.NewRequest(http.MethodPost, "/mcp/", nil)
	req.Header.Set("Authorization", "Bearer invalid_token")
	rec = httptest.NewRecorder()
	mcpSrv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid bearer token, got %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/mcp/", nil)
	req.Header.Set("Authorization", "Bearer "+workerTok)
	rec = httptest.NewRecorder()
	mcpSrv.ServeHTTP(rec, req)
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("valid bearer token was rejected")
	}

	// Verify worker cannot see fleet_* or memory_promote.
	wSrv, _ := mcpSrv.ScopedServer(workerTok)
	wSess := connectInMemory(t, wSrv)
	wTools, err := wSess.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("worker ListTools: %v", err)
	}
	for _, tool := range wTools.Tools {
		if tool.Name == "fleet_delegate" || tool.Name == "fleet_recommend_agent" || tool.Name == "memory_promote" || tool.Name == "workspace_merge" {
			t.Fatalf("worker should not have access to orchestrator tool %q", tool.Name)
		}
	}

	// Worker writes a memory entry -> must become draft with author_agent="codex".
	putRes, err := wSess.CallTool(ctx, &mcp.CallToolParams{
		Name: "memory_put",
		Arguments: map[string]any{
			"topic_key": "pitfall/sqlite-lock",
			"kind":      "pitfall",
			"content":   "SetMaxOpenConns(1) avoids SQLITE_BUSY",
		},
	})
	if err != nil {
		t.Fatalf("worker memory_put: %v", err)
	}
	var saved store.MemoryEntry
	txt := putRes.Content[0].(*mcp.TextContent).Text
	if err := json.Unmarshal([]byte(txt), &saved); err != nil {
		t.Fatalf("decode memory_put result: %v", err)
	}
	if saved.Status != store.MemoryStatusDraft || saved.AuthorAgent != "codex" {
		t.Fatalf("expected draft/codex, got %s/%s", saved.Status, saved.AuthorAgent)
	}

	// Orchestrator sees fleet_delegate and can promote worker's draft to canonical.
	oSrv, _ := mcpSrv.ScopedServer(orchTok)
	oSess := connectInMemory(t, oSrv)
	oTools, err := oSess.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("orchestrator ListTools: %v", err)
	}
	hasDelegate, hasRecommend := false, false
	for _, tool := range oTools.Tools {
		if tool.Name == "fleet_delegate" {
			hasDelegate = true
		}
		if tool.Name == "fleet_recommend_agent" {
			hasRecommend = true
		}
	}
	if !hasDelegate {
		t.Fatalf("orchestrator missing fleet_delegate tool")
	}
	if !hasRecommend {
		t.Fatalf("orchestrator missing fleet_recommend_agent tool")
	}

	promRes, err := oSess.CallTool(ctx, &mcp.CallToolParams{
		Name: "memory_promote",
		Arguments: map[string]any{
			"id":     saved.ID,
			"status": "canonical",
		},
	})
	if err != nil {
		t.Fatalf("orchestrator memory_promote: %v", err)
	}
	var promoted store.MemoryEntry
	if err := json.Unmarshal([]byte(promRes.Content[0].(*mcp.TextContent).Text), &promoted); err != nil {
		t.Fatal(err)
	}
	if promoted.Status != store.MemoryStatusCanonical {
		t.Fatalf("expected canonical after promotion, got %s", promoted.Status)
	}
}

func (stubControlPlane) WaitRuns(context.Context, []string, time.Duration) (any, error) {
	return nil, nil
}

func TestWaitTimeout(t *testing.T) {
	for in, want := range map[int]time.Duration{0: 300 * time.Second, -5: 300 * time.Second, 60: 60 * time.Second, 5000: 1800 * time.Second} {
		if got := waitTimeout(in); got != want {
			t.Errorf("waitTimeout(%d) = %v, want %v", in, got, want)
		}
	}
}

func TestFleetWaitRejectsEmptyAndForeign(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	mine, err := st.CreateSession(ctx, proj.ID, "mine", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateSession(ctx, proj.ID, "other", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, &store.Workspace{ProjectID: proj.ID, Name: "main", Path: "/tmp/demo", Branch: "main", IsMain: true})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := st.CreateRun(ctx, &store.Run{SessionID: other.ID, WorkspaceID: ws.ID, AgentID: "codex", Role: store.RoleWorker, SafetyTier: "read_only", Status: store.RunRunning, Prompt: "x"})
	if err != nil {
		t.Fatal(err)
	}
	mcpSrv := New(st, stubControlPlane{})
	orchTok := mcpSrv.RegisterRun(RunScope{ProjectID: proj.ID, SessionID: mine.ID, RunID: "run_orch", AgentID: "claude", Role: store.RoleOrchestrator})
	workerTok := mcpSrv.RegisterRun(RunScope{ProjectID: proj.ID, SessionID: mine.ID, RunID: "run_worker", AgentID: "codex", Role: store.RoleWorker})

	oSrv, _ := mcpSrv.ScopedServer(orchTok)
	oSess := connectInMemory(t, oSrv)
	for name, ids := range map[string][]string{"empty": {}, "foreign": {foreign.ID}} {
		res, err := oSess.CallTool(ctx, &mcp.CallToolParams{Name: "fleet_wait", Arguments: map[string]any{"run_ids": ids}})
		if err == nil && (res == nil || !res.IsError) {
			t.Fatalf("%s: expected a tool error", name)
		}
	}

	wSrv, _ := mcpSrv.ScopedServer(workerTok)
	wTools, err := connectInMemory(t, wSrv).ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range wTools.Tools {
		if tool.Name == "fleet_wait" {
			t.Fatal("worker must not see fleet_wait")
		}
	}
}

func TestMemoryPromoteRejectsOtherProject(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	projA, _ := st.UpsertProject(ctx, "a", "/tmp/a", "main", "claude")
	projB, _ := st.UpsertProject(ctx, "b", "/tmp/b", "main", "claude")
	other, err := st.PutMemory(ctx, &store.MemoryEntry{ProjectID: projB.ID, TopicKey: "k", Kind: "fact", Status: store.MemoryStatusDraft, Content: "b"})
	if err != nil {
		t.Fatal(err)
	}
	own, err := st.PutMemory(ctx, &store.MemoryEntry{ProjectID: projA.ID, TopicKey: "k", Kind: "fact", Status: store.MemoryStatusDraft, Content: "a"})
	if err != nil {
		t.Fatal(err)
	}

	m := New(st, stubControlPlane{})
	tok := m.RegisterRun(RunScope{ProjectID: projA.ID, RunID: "run_o", AgentID: "claude", Role: store.RoleOrchestrator})
	srv, _ := m.ScopedServer(tok)
	sess := connectInMemory(t, srv)

	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "memory_promote", Arguments: map[string]any{"id": other.ID, "status": "canonical"}})
	if err == nil && (res == nil || !res.IsError) {
		t.Fatalf("expected tool error promoting another project's entry")
	}
	got, err := st.GetMemory(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != store.MemoryStatusDraft {
		t.Fatalf("other project's entry status = %s, want draft", got.Status)
	}

	res, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "memory_promote", Arguments: map[string]any{"id": own.ID, "status": "canonical"}})
	if err != nil || res.IsError {
		t.Fatalf("same-project promote failed: %v %+v", err, res)
	}
	got, _ = st.GetMemory(ctx, own.ID)
	if got.Status != store.MemoryStatusCanonical {
		t.Fatalf("own entry status = %s, want canonical", got.Status)
	}
}

func TestClaudeAllowlistMatchesScopedTools(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, err := st.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	if err != nil {
		t.Fatal(err)
	}
	m := New(st, stubControlPlane{})

	type kind struct {
		role        string
		coordinator bool
	}
	for _, k := range []kind{{store.RoleWorker, false}, {store.RoleOrchestrator, false}, {store.RoleOrchestrator, true}} {
		role := k.role
		tok := m.RegisterRun(RunScope{ProjectID: proj.ID, RunID: fmt.Sprintf("run_%s_%v", role, k.coordinator), AgentID: "claude", Role: role, ProjectCoordinator: k.coordinator})
		srv, _ := m.ScopedServer(tok)
		tools, err := connectInMemory(t, srv).ListTools(ctx, &mcp.ListToolsParams{})
		if err != nil {
			t.Fatal(err)
		}
		for _, mergeNeedsApproval := range []bool{false, true} {
			// workspace_merge is the one tool withheld from Claude, and only
			// while a merge would land without the user's approval.
			withheld := adapter.ClaudeWithheldTools(mergeNeedsApproval)
			if mergeNeedsApproval && len(withheld) != 0 {
				t.Fatalf("no tool should be withheld when merges need approval, got %v", withheld)
			}
			if !mergeNeedsApproval && !slices.Equal(withheld, []string{"workspace_merge"}) {
				t.Fatalf("withheld tools without merge approval = %v", withheld)
			}
			registered := map[string]bool{}
			var want []string
			for _, tool := range tools.Tools {
				registered[tool.Name] = true
				if !slices.Contains(withheld, tool.Name) {
					want = append(want, "mcp__reeve__"+tool.Name)
				}
			}
			if role == store.RoleOrchestrator {
				for _, w := range withheld {
					if !registered[w] {
						t.Fatalf("withheld tool %q is not registered for the orchestrator", w)
					}
				}
			}
			got := adapter.ClaudeAllowedTools(role, mergeNeedsApproval, k.coordinator)
			sort.Strings(want)
			sort.Strings(got)
			if !slices.Equal(want, got) {
				t.Fatalf("%s coordinator=%v (merge approval %v): allowlist %v, scoped tools %v", role, k.coordinator, mergeNeedsApproval, got, want)
			}
		}
	}
}

type modelPlane struct {
	stubControlPlane
	gotMap   MapInput
	gotScope RunScope
}

func (p *modelPlane) ListModels() []models.ModelInfo {
	return []models.ModelInfo{{Alias: "local-llama", Free: true, ContextTokens: 50176}}
}

func (p *modelPlane) CompleteModel(context.Context, RunScope, models.CompleteRequest) (*models.CompleteResponse, error) {
	return &models.CompleteResponse{Content: "ok", TruncatedFiles: []string{"big.log"}}, nil
}

func (p *modelPlane) MapModel(_ context.Context, scope RunScope, in MapInput) (*MapResult, error) {
	p.gotMap, p.gotScope = in, scope
	return &MapResult{Results: []MapFileResult{{File: "a.go", Content: "sum"}}, RemainingFiles: []string{"b.go"}}, nil
}

func TestModelToolsForWorkers(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	plane := &modelPlane{}
	m := New(st, plane)
	tok := m.RegisterRun(RunScope{ProjectID: "p", RunID: "run_w", AgentID: "codex", Role: store.RoleWorker})
	srv, _ := m.ScopedServer(tok)
	sess := connectInMemory(t, srv)

	tools, err := sess.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	descriptions := map[string]string{}
	for _, tool := range tools.Tools {
		descriptions[tool.Name] = tool.Description
	}
	for _, name := range []string{"model_list", "model_complete", "model_map"} {
		if descriptions[name] == "" {
			t.Fatalf("worker token lacks %s", name)
		}
	}
	if d := descriptions["model_map"]; !strings.Contains(d, "remaining_files") || !strings.Contains(d, "40") {
		t.Errorf("model_map description must explain remaining_files and the file cap: %q", d)
	}
	if d := descriptions["model_complete"]; !strings.Contains(d, "free") || !strings.Contains(d, "truncated_files") {
		t.Errorf("model_complete description must mention free models and truncated_files: %q", d)
	}

	text := func(name string, args map[string]any) string {
		t.Helper()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	if out := text("model_complete", map[string]any{"model": "local-llama", "prompt": "p"}); !strings.Contains(out, `"truncated_files":["big.log"]`) {
		t.Errorf("model_complete result lacks truncated_files: %s", out)
	}
	out := text("model_map", map[string]any{"model": "local-llama", "prompt": "summarise", "files": []string{"a.go", "b.go"}, "json_mode": true})
	if !strings.Contains(out, `"remaining_files":["b.go"]`) || !strings.Contains(out, `"file":"a.go"`) {
		t.Errorf("model_map result = %s", out)
	}
	if plane.gotMap.Model != "local-llama" || plane.gotMap.Prompt != "summarise" || !slices.Equal(plane.gotMap.Files, []string{"a.go", "b.go"}) || !plane.gotMap.JSONMode {
		t.Errorf("model_map input = %+v", plane.gotMap)
	}
	if plane.gotScope.RunID != "run_w" {
		t.Errorf("model_map scope came from arguments, not the token: %+v", plane.gotScope)
	}
}

type askPlane struct {
	stubControlPlane
	gotScope RunScope
	gotIn    AskUserInput
}

func (p *askPlane) AskUser(_ context.Context, scope RunScope, in AskUserInput) (*store.Decision, error) {
	p.gotScope, p.gotIn = scope, in
	return &store.Decision{ID: "dec_1", Question: in.Question, Reversible: in.Reversible, Status: store.DecisionOpen}, nil
}

func TestAskUserIsOfferedToEveryRoleAndUsesTheTokenScope(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, role := range []string{store.RoleWorker, store.RoleOrchestrator} {
		plane := &askPlane{}
		m := New(st, plane)
		tok := m.RegisterRun(RunScope{ProjectID: "p1", SessionID: "s1", RunID: "run_" + role, AgentID: "codex", Role: role})
		srv, _ := m.ScopedServer(tok)
		sess := connectInMemory(t, srv)
		for _, reversible := range []bool{true, false} {
			res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "ask_user", Arguments: map[string]any{
				"question":    "Which database?",
				"options":     []map[string]any{{"label": "SQLite"}, {"label": "Postgres", "consequence": "Needs a server"}},
				"recommended": 0,
				"reversible":  reversible,
			}})
			if err != nil || res.IsError {
				t.Fatalf("%s ask_user: %v %v", role, res, err)
			}
			if plane.gotScope.RunID != "run_"+role || plane.gotScope.SessionID != "s1" {
				t.Fatalf("scope = %+v", plane.gotScope)
			}
			if len(plane.gotIn.Options) != 2 || plane.gotIn.Options[1].Consequence != "Needs a server" {
				t.Fatalf("input = %+v", plane.gotIn)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			var out struct {
				DecisionID string `json:"decision_id"`
				Guidance   string `json:"guidance"`
			}
			if err := json.Unmarshal([]byte(text), &out); err != nil {
				t.Fatalf("result %q: %v", text, err)
			}
			if out.DecisionID != "dec_1" {
				t.Fatalf("result = %+v", out)
			}
			wantWord := "Stop"
			if reversible {
				wantWord = "Carry on"
			}
			if !strings.Contains(out.Guidance, wantWord) {
				t.Fatalf("reversible=%v guidance %q lacks %q", reversible, out.Guidance, wantWord)
			}
		}
	}
}

type checklistPlane struct {
	stubControlPlane
	gotScope RunScope
	gotIn    ChecklistInput
}

func (p *checklistPlane) UpdateChecklist(_ context.Context, scope RunScope, in ChecklistInput) (*store.Checklist, error) {
	p.gotScope, p.gotIn = scope, in
	return &store.Checklist{SessionID: scope.SessionID, Title: in.Title}, nil
}

func TestUpdateChecklistIsForTheOrchestratorOnly(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	plane := &checklistPlane{}
	m := New(st, plane)

	workerTok := m.RegisterRun(RunScope{ProjectID: "p1", SessionID: "s1", RunID: "run_w", Role: store.RoleWorker})
	wsrv, _ := m.ScopedServer(workerTok)
	tools, err := connectInMemory(t, wsrv).ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "update_checklist" {
			t.Fatal("workers must not see update_checklist")
		}
	}

	orchTok := m.RegisterRun(RunScope{ProjectID: "p1", SessionID: "s1", RunID: "run_o", AgentID: "claude", Role: store.RoleOrchestrator})
	osrv, _ := m.ScopedServer(orchTok)
	res, err := connectInMemory(t, osrv).CallTool(ctx, &mcp.CallToolParams{Name: "update_checklist", Arguments: map[string]any{
		"title": "Fix login",
		"steps": []map[string]any{{"text": "Reproduce", "status": "done"}, {"text": "Fix", "status": "active"}},
	}})
	if err != nil || res.IsError {
		t.Fatalf("update_checklist: %v %v", res, err)
	}
	if plane.gotScope.RunID != "run_o" || plane.gotIn.Title != "Fix login" || len(plane.gotIn.Steps) != 2 || plane.gotIn.Steps[1].Status != "active" {
		t.Fatalf("scope %+v input %+v", plane.gotScope, plane.gotIn)
	}
}
