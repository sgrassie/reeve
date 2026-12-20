package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/store"
)

// RunScope identifies the authenticated agent run attached to an MCP URL token.
type RunScope struct {
	Token       string
	ProjectID   string
	SessionID   string
	RunID       string
	WorkspaceID string
	AgentID     string
	Role        string // store.RoleOrchestrator or store.RoleWorker
	// ProjectCoordinator is set for the orchestrator of a project's
	// coordinator conversation, which gets the project_* tools.
	ProjectCoordinator bool
}

// ControlPlane defines the coordinator actions exposed through MCP tools.
type ControlPlane interface {
	ListAgents(ctx context.Context) (any, error)
	RecommendFleetAgent(ctx context.Context, projectID, prompt string) (any, error)
	ListModels() []models.ModelInfo
	CompleteModel(ctx context.Context, scope RunScope, req models.CompleteRequest) (*models.CompleteResponse, error)
	MapModel(ctx context.Context, scope RunScope, in MapInput) (*MapResult, error)
	Delegate(ctx context.Context, scope RunScope, req DelegateInput) (any, error)
	Handoff(ctx context.Context, scope RunScope, req HandoffInput) (any, error)
	TaskStatus(ctx context.Context, runID string) (any, error)
	WaitRuns(ctx context.Context, runIDs []string, timeout time.Duration) (any, error)
	MessageWorker(ctx context.Context, scope RunScope, runID, message string) (any, error)
	CancelRun(ctx context.Context, runID string) error

	ListWorkspaces(ctx context.Context, projectID string) ([]*store.Workspace, error)
	DiffWorkspace(ctx context.Context, projectID, workspaceName, against string) (stat, patch string, err error)
	CheckpointWorkspace(ctx context.Context, projectID, workspaceName, runID, summary string) (*store.Checkpoint, error)
	RollbackWorkspace(ctx context.Context, projectID, workspaceName, checkpointID string) error
	MergeWorkspace(ctx context.Context, projectID, workspaceName, runID, strategy string) (any, error)

	AskUser(ctx context.Context, scope RunScope, in AskUserInput) (*store.Decision, error)
	UpdateChecklist(ctx context.Context, scope RunScope, in ChecklistInput) (*store.Checklist, error)

	ProjectSessions(ctx context.Context, scope RunScope) ([]SessionSummary, error)
	StartProjectSession(ctx context.Context, scope RunScope, in StartSessionInput) (*StartedSession, error)
	MessageSession(ctx context.Context, scope RunScope, sessionID, message string) (*StartedSession, error)
	ReadSession(ctx context.Context, scope RunScope, sessionID string) (*SessionReadout, error)

	PutOutputFile(ctx context.Context, scope RunScope, in FilesPutInput) (*store.Output, error)
	ListOutputFiles(ctx context.Context, scope RunScope) ([]*store.Output, error)
	ReadOutputFile(ctx context.Context, scope RunScope, path string) (*FileContent, error)
}

// SessionSummary is one work session as the project coordinator sees it.
type SessionSummary struct {
	ID              string    `json:"id"`
	Title           string    `json:"title"`
	State           string    `json:"state"`
	Reasons         []string  `json:"reasons,omitempty"`
	Orchestrator    string    `json:"orchestrator"`
	Model           string    `json:"model,omitempty"`
	Progress        string    `json:"progress,omitempty"`
	OpenDecisions   int       `json:"open_decisions,omitempty"`
	ParentSessionID string    `json:"parent_session_id,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// StartSessionInput starts a work session from the project coordinator.
type StartSessionInput struct {
	Title        string `json:"title" jsonschema:"Short title naming the work, as the user would"`
	Prompt       string `json:"prompt" jsonschema:"The first message to the session's orchestrator: the goal, scope, constraints and what done looks like"`
	Orchestrator string `json:"orchestrator,omitempty" jsonschema:"Optional orchestrator agent; omit for the project default"`
	Model        string `json:"model,omitempty" jsonschema:"Optional orchestrator model; omit for the agent's default"`
}

// StartedSession is a session and the orchestrator turn just started in it.
type StartedSession struct {
	Session *store.Session `json:"session"`
	RunID   string         `json:"run_id"`
}

// SessionTurn is one orchestrator turn, clipped.
type SessionTurn struct {
	RunID  string    `json:"run_id"`
	Status string    `json:"status"`
	Prompt string    `json:"prompt"`
	Output string    `json:"output,omitempty"`
	At     time.Time `json:"at"`
}

// SessionReadout is what the coordinator reads about one session.
type SessionReadout struct {
	Session       *store.Session    `json:"session"`
	State         string            `json:"state"`
	Checklist     *store.Checklist  `json:"checklist,omitempty"`
	OpenDecisions []*store.Decision `json:"open_decisions,omitempty"`
	RecentTurns   []SessionTurn     `json:"recent_turns"`
}

// ChecklistInput is the whole progress checklist for the session.
type ChecklistInput struct {
	Title string                `json:"title,omitempty" jsonschema:"Short header naming the work"`
	Steps []store.ChecklistStep `json:"steps" jsonschema:"Every step in the order the work happens; status is done, active or pending"`
}

// AskUserOption is one answer offered to the user.
type AskUserOption struct {
	Label       string `json:"label" jsonschema:"Short option name, a few words"`
	Consequence string `json:"consequence,omitempty" jsonschema:"One sentence on what happens if the user picks it"`
}

// AskUserInput is a structured question for the user.
type AskUserInput struct {
	Question    string          `json:"question" jsonschema:"The question, about twelve words, phrased as the user would ask it"`
	Options     []AskUserOption `json:"options" jsonschema:"2 to 4 options"`
	Recommended int             `json:"recommended" jsonschema:"Index (from 0) of the option you recommend"`
	Reversible  bool            `json:"reversible" jsonschema:"True if work on the recommended option can be undone after the user sees it, so you may carry on with it while waiting"`
}

// askUserResult is what ask_user returns to the agent.
type askUserResult struct {
	DecisionID string `json:"decision_id"`
	Status     string `json:"status"`
	Guidance   string `json:"guidance"`
}

func askUserGuidance(reversible bool) string {
	if reversible {
		return "Carry on with the recommended option. The user's answer arrives as a later message naming this decision_id; change course then if they chose differently."
	}
	return "Stop work that depends on this decision and end your turn with a short summary. The user's answer arrives as a later message naming this decision_id."
}

// MaxMapFiles caps one model_map call.
const MaxMapFiles = 40

// MapInput asks for one prompt to be run over each file in turn.
type MapInput struct {
	Model     string   `json:"model" jsonschema:"Configured model alias returned by model_list"`
	Prompt    string   `json:"prompt" jsonschema:"Instruction applied to each file separately, with the expected output"`
	Files     []string `json:"files" jsonschema:"Workspace-relative files, at most 40. Exclude credentials and secrets."`
	System    string   `json:"system,omitempty" jsonschema:"Optional system prompt"`
	MaxTokens int      `json:"max_tokens,omitempty" jsonschema:"Optional max tokens per file"`
	JSONMode  bool     `json:"json_mode,omitempty" jsonschema:"Request JSON object output for each file"`
}

type MapFileResult struct {
	File      string `json:"file"`
	Content   string `json:"content"`
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// MapResult holds one entry per file processed, in input order.
// RemainingFiles lists files not reached before the call's deadline.
type MapResult struct {
	Results        []MapFileResult `json:"results"`
	RemainingFiles []string        `json:"remaining_files,omitempty"`
	InputTokens    int64           `json:"input_tokens"`
	OutputTokens   int64           `json:"output_tokens"`
}

type DelegateInput struct {
	Agent         string `json:"agent" jsonschema:"Installed CLI agent ID returned by fleet_list_agents"`
	Prompt        string `json:"prompt" jsonschema:"Task instructions for the worker agent"`
	WorkspaceMode string `json:"workspace_mode,omitempty" jsonschema:"new_worktree (default), reuse_worktree, or read_only"`
	WorkspaceName string `json:"workspace_name,omitempty" jsonschema:"Worktree name to create or reuse"`
	Model         string `json:"model,omitempty" jsonschema:"Optional model override for the worker"`
	SafetyTier    string `json:"safety_tier,omitempty" jsonschema:"read_only, worktree_auto, or full"`
	Async         bool   `json:"async,omitempty" jsonschema:"Return a run_id for fleet_task_status. By default, wait and return the worker output."`
}

type HandoffInput struct {
	WorkspaceName    string `json:"workspace_name" jsonschema:"Existing worktree name to hand off"`
	ToAgent          string `json:"to_agent" jsonschema:"Incoming agent ID taking over this worktree"`
	Instruction      string `json:"instruction" jsonschema:"Instructions for the incoming agent"`
	Model            string `json:"model,omitempty" jsonschema:"Optional model override"`
	CreateCheckpoint *bool  `json:"create_checkpoint,omitempty" jsonschema:"Create a git checkpoint before handoff (default true)"`
	Async            bool   `json:"async,omitempty" jsonschema:"When true, start handoff asynchronously"`
}

type Server struct {
	store *store.Store
	cp    ControlPlane

	mu       sync.RWMutex
	scopes   map[string]RunScope
	servers  map[string]*mcp.Server
	handlers map[string]http.Handler
}

func New(st *store.Store, cp ControlPlane) *Server {
	return &Server{
		store:    st,
		cp:       cp,
		scopes:   make(map[string]RunScope),
		servers:  make(map[string]*mcp.Server),
		handlers: make(map[string]http.Handler),
	}
}

// RegisterRun mints a scoped MCP token and builds a role-restricted MCP server instance.
func (s *Server) RegisterRun(scope RunScope) string {
	if scope.Token == "" {
		scope.Token = "tok_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}
	srv := s.buildScopedServer(scope)
	handler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return srv
	}, &mcp.StreamableHTTPOptions{
		Stateless: true,
	})

	s.mu.Lock()
	s.scopes[scope.Token] = scope
	s.servers[scope.Token] = srv
	s.handlers[scope.Token] = handler
	s.mu.Unlock()
	return scope.Token
}

func (s *Server) UnregisterRun(token string) {
	s.mu.Lock()
	delete(s.scopes, token)
	delete(s.servers, token)
	delete(s.handlers, token)
	s.mu.Unlock()
}

// ScopedServer returns the in-process *mcp.Server for a token (useful for direct tests).
func (s *Server) ScopedServer(token string) (*mcp.Server, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	srv, ok := s.servers[token]
	return srv, ok
}

// ServeHTTP dispatches /mcp/<token> requests to the matching run's scoped MCP handler.
// A request to the bare /mcp/ endpoint may instead carry the run token as an
// "Authorization: Bearer <token>" header, so adapters can keep the token out of
// process arguments.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.URL.Path, "/mcp/")
	token = strings.Trim(token, "/")
	if idx := strings.IndexByte(token, '/'); idx >= 0 {
		token = token[:idx]
	}
	if token == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
			token = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		}
	}

	s.mu.RLock()
	h, ok := s.handlers[token]
	s.mu.RUnlock()
	if !ok {
		http.Error(w, "invalid or expired MCP run token", http.StatusUnauthorized)
		return
	}
	h.ServeHTTP(w, r)
}

func (s *Server) buildScopedServer(scope RunScope) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "reeve",
		Version: "0.1.0",
	}, nil)

	s.registerMemoryTools(srv, scope)
	s.registerModelTools(srv, scope)
	s.registerWorkspaceReadTools(srv, scope)

	s.registerAskUserTool(srv, scope)
	s.registerFileTools(srv, scope)

	if scope.Role == store.RoleOrchestrator {
		s.registerOrchestratorTools(srv, scope)
		if scope.ProjectCoordinator {
			s.registerProjectTools(srv, scope)
		}
	}
	return srv
}

func (s *Server) registerAskUserTool(srv *mcp.Server, scope RunScope) {
	mcp.AddTool(srv, &mcp.Tool{
		Name: "ask_user",
		Description: "Put a decision to the user as a card with 2-4 options and your recommendation. Use it when a choice changes the user's goal or a step cannot be undone, " +
			"not for questions you can answer yourself. Returns at once; the answer arrives later as a message.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in AskUserInput) (*mcp.CallToolResult, any, error) {
		d, err := s.cp.AskUser(ctx, scope, in)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(askUserResult{DecisionID: d.ID, Status: d.Status, Guidance: askUserGuidance(d.Reversible)})
	})
}

func (s *Server) registerMemoryTools(srv *mcp.Server, scope RunScope) {
	type searchArgs struct {
		Query  string `json:"query" jsonschema:"Full-text search query"`
		Kind   string `json:"kind,omitempty" jsonschema:"Optional filter: decision, fact, pitfall, handoff, todo"`
		Status string `json:"status,omitempty" jsonschema:"Optional filter: canonical or draft"`
		Limit  int    `json:"limit,omitempty" jsonschema:"Max entries to return (default 10)"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "memory_search",
		Description: "Search shared project memory using full-text search.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in searchArgs) (*mcp.CallToolResult, any, error) {
		entries, err := s.store.SearchMemory(ctx, scope.ProjectID, in.Query, in.Kind, in.Status, in.Limit)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(entries)
	})

	type getArgs struct {
		TopicKey string `json:"topic_key" jsonschema:"Topic key such as arch/auth-middleware"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "memory_get",
		Description: "Retrieve shared memory entries by topic_key.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getArgs) (*mcp.CallToolResult, any, error) {
		entries, err := s.store.GetMemoryByKey(ctx, scope.ProjectID, in.TopicKey)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(entries)
	})

	type listArgs struct {
		Kind   string `json:"kind,omitempty" jsonschema:"Optional kind filter"`
		Status string `json:"status,omitempty" jsonschema:"Optional status filter"`
		Limit  int    `json:"limit,omitempty" jsonschema:"Max entries (default 30)"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "memory_list",
		Description: "List shared project memory entries.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listArgs) (*mcp.CallToolResult, any, error) {
		entries, err := s.store.ListMemory(ctx, scope.ProjectID, "", in.Kind, in.Status, in.Limit)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(entries)
	})

	type putArgs struct {
		TopicKey string   `json:"topic_key" jsonschema:"Stable topic key e.g. arch/auth-flow"`
		Kind     string   `json:"kind" jsonschema:"decision, fact, pitfall, handoff, or todo"`
		Content  string   `json:"content" jsonschema:"Concise factual note to store in shared project memory"`
		Tags     []string `json:"tags,omitempty" jsonschema:"Optional tags"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "memory_put",
		Description: "Write an entry to shared project memory. Worker writes are stored as draft until promoted by the orchestrator or user.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in putArgs) (*mcp.CallToolResult, any, error) {
		status := store.MemoryStatusDraft
		if scope.Role == store.RoleOrchestrator {
			status = store.MemoryStatusCanonical
		}
		entry, err := s.store.PutMemory(ctx, &store.MemoryEntry{
			ProjectID:   scope.ProjectID,
			WorkspaceID: scope.WorkspaceID,
			TopicKey:    in.TopicKey,
			Kind:        in.Kind,
			Status:      status,
			Content:     in.Content,
			Tags:        in.Tags,
			AuthorAgent: scope.AgentID,
			RunID:       scope.RunID,
		})
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(entry)
	})
}

func (s *Server) registerModelTools(srv *mcp.Server, scope RunScope) {
	type emptyArgs struct{}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "model_list",
		Description: "List model aliases for model_complete and model_map, with each one's context_tokens, whether it is free (a local model that costs no subscription quota) and whether its server is reachable.",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		return jsonResult(s.cp.ListModels())
	})

	type modelCompleteArgs struct {
		Model        string   `json:"model" jsonschema:"Configured model alias returned by model_list"`
		Prompt       string   `json:"prompt" jsonschema:"Prompt for the delegatable model"`
		System       string   `json:"system,omitempty" jsonschema:"Optional system prompt"`
		ContextFiles []string `json:"context_files,omitempty" jsonschema:"Optional workspace-relative files to send to the configured endpoint. Exclude credentials and secrets."`
		MaxTokens    int      `json:"max_tokens,omitempty" jsonschema:"Optional max tokens"`
		JSONMode     bool     `json:"json_mode,omitempty" jsonschema:"Request JSON object output"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "model_complete",
		Description: "Send one bounded task to a configured model and return its output. A model that model_list marks free costs no subscription quota: use it to summarise, search or triage large files, logs and diffs through context_files instead of reading them yourself, for first-pass review, and to draft boilerplate, tests and docs that you then check. Attached files share the model's context; truncated_files and omitted_files in the result say what did not fit. A local model may take a few minutes.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in modelCompleteArgs) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.CompleteModel(ctx, scope, models.CompleteRequest{
			ModelAlias:   in.Model,
			System:       in.System,
			Prompt:       in.Prompt,
			ContextFiles: in.ContextFiles,
			MaxTokens:    in.MaxTokens,
			JSONMode:     in.JSONMode,
		})
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "model_map",
		Description: "Run one prompt over each of up to 40 workspace files, one model call per file, and return a result per file. Use it with a free model to summarise, extract from or review many files in a single tool call. A file that fails has an error in its entry and does not stop the others. If the call runs out of time it returns the results so far and remaining_files: call again with those files.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in MapInput) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.MapModel(ctx, scope, in)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})
}

func (s *Server) registerWorkspaceReadTools(srv *mcp.Server, scope RunScope) {
	type emptyArgs struct{}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "workspace_list",
		Description: "List active git worktrees for the current project.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		list, err := s.cp.ListWorkspaces(ctx, scope.ProjectID)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(list)
	})

	type diffArgs struct {
		WorkspaceName string `json:"workspace_name" jsonschema:"Name of the worktree (e.g. wt/auth-refactor)"`
		Against       string `json:"against,omitempty" jsonschema:"base (default) or last_checkpoint"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "workspace_diff",
		Description: "Inspect diff stats and unified patch for a git worktree.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in diffArgs) (*mcp.CallToolResult, any, error) {
		stat, patch, err := s.cp.DiffWorkspace(ctx, scope.ProjectID, in.WorkspaceName, in.Against)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(map[string]string{"stat": stat, "patch": patch})
	})
}

func (s *Server) registerOrchestratorTools(srv *mcp.Server, scope RunScope) {
	type emptyArgs struct{}
	type recommendArgs struct {
		Prompt string `json:"prompt" jsonschema:"Task or subtask to route to a CLI worker"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "fleet_recommend_agent",
		Description: "Rank installed CLI agent and model choices for a task using configured strengths, project history and quota. Review blocked candidates and reasons before delegating.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in recommendArgs) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.RecommendFleetAgent(ctx, scope.ProjectID, in.Prompt)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "fleet_list_agents",
		Description: "List available worker agents, quota pool status/reset countdowns, and delegatable local/OpenAI models.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		info, err := s.cp.ListAgents(ctx)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(info)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "fleet_delegate",
		Description: "Delegate a task to an installed CLI worker for repo inspection, edits, or tests. Use a worktree for changes and read_only for analysis.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in DelegateInput) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.Delegate(ctx, scope, in)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "fleet_handoff",
		Description: "Checkpoint an existing worktree and hand it over to a different agent so it can pick up where the previous agent left off.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in HandoffInput) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.Handoff(ctx, scope, in)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	type runIDArgs struct {
		RunID string `json:"run_id" jsonschema:"ID of a delegated run in the current session"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "fleet_task_status",
		Description: "Read the status and final output of a delegated run in this session. Use after an asynchronous fleet_delegate or fleet_handoff.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in runIDArgs) (*mcp.CallToolResult, any, error) {
		if err := s.checkDelegatedRun(ctx, scope, in.RunID, false); err != nil {
			return nil, nil, err
		}
		res, err := s.cp.TaskStatus(ctx, in.RunID)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	type waitArgs struct {
		RunIDs     []string `json:"run_ids" jsonschema:"IDs of delegated runs in the current session to wait for"`
		TimeoutSec int      `json:"timeout_sec,omitempty" jsonschema:"Maximum seconds to wait (default 300, maximum 1800)"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "fleet_wait",
		Description: "Block until every listed delegated run has finished (completed, failed or cancelled) or the timeout passes. Returns each run's status, output and error, plus timed_out.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in waitArgs) (*mcp.CallToolResult, any, error) {
		if len(in.RunIDs) == 0 {
			return nil, nil, fmt.Errorf("run_ids is required")
		}
		seen := make(map[string]struct{}, len(in.RunIDs))
		deduped := make([]string, 0, len(in.RunIDs))
		for _, id := range in.RunIDs {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			deduped = append(deduped, id)
		}
		if len(deduped) > 32 {
			return nil, nil, fmt.Errorf("too many run_ids (max 32)")
		}
		for _, id := range deduped {
			if err := s.checkDelegatedRun(ctx, scope, id, false); err != nil {
				return nil, nil, err
			}
		}
		res, err := s.cp.WaitRuns(ctx, deduped, waitTimeout(in.TimeoutSec))
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	type messageArgs struct {
		RunID   string `json:"run_id" jsonschema:"ID of the worker run to resume/message"`
		Message string `json:"message" jsonschema:"Follow-up instructions for that worker"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "fleet_message_worker",
		Description: "Send follow-up instructions to a worker run in its existing worktree.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in messageArgs) (*mcp.CallToolResult, any, error) {
		if err := s.checkDelegatedRun(ctx, scope, in.RunID, true); err != nil {
			return nil, nil, err
		}
		res, err := s.cp.MessageWorker(ctx, scope, in.RunID, in.Message)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "fleet_cancel",
		Description: "Cancel a running worker and release its worktree lock.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in runIDArgs) (*mcp.CallToolResult, any, error) {
		if err := s.checkDelegatedRun(ctx, scope, in.RunID, false); err != nil {
			return nil, nil, err
		}
		if err := s.cp.CancelRun(ctx, in.RunID); err != nil {
			return nil, nil, err
		}
		return jsonResult(map[string]any{"cancelled": true, "run_id": in.RunID})
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "update_checklist",
		Description: "Show the user a progress checklist for this session. Each call replaces the whole checklist. " +
			"Post one when work has several steps, and update it as each step finishes.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ChecklistInput) (*mcp.CallToolResult, any, error) {
		c, err := s.cp.UpdateChecklist(ctx, scope, in)
		if err != nil {
			return nil, nil, err
		}
		done, total := c.Progress()
		return jsonResult(map[string]any{"updated": true, "done": done, "total": total})
	})

	type promoteArgs struct {
		ID     string `json:"id" jsonschema:"Memory entry ID"`
		Status string `json:"status" jsonschema:"canonical or archived"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "memory_promote",
		Description: "Promote a worker draft memory entry to canonical or archive it.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in promoteArgs) (*mcp.CallToolResult, any, error) {
		if in.Status != store.MemoryStatusCanonical && in.Status != store.MemoryStatusArchived {
			return nil, nil, fmt.Errorf("invalid status %q: must be canonical or archived", in.Status)
		}
		existing, err := s.store.GetMemory(ctx, in.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("memory entry %q: %w", in.ID, err)
		}
		if existing.ProjectID != scope.ProjectID {
			return nil, nil, fmt.Errorf("memory entry %q: %w", in.ID, store.ErrNotFound)
		}
		entry, err := s.store.PromoteMemory(ctx, in.ID, in.Status)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(entry)
	})

	type checkpointArgs struct {
		WorkspaceName string `json:"workspace_name" jsonschema:"Worktree name"`
		Summary       string `json:"summary" jsonschema:"Short description of this checkpoint"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "workspace_checkpoint",
		Description: "Snapshot a worktree's current state to a git checkpoint ref.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in checkpointArgs) (*mcp.CallToolResult, any, error) {
		cp, err := s.cp.CheckpointWorkspace(ctx, scope.ProjectID, in.WorkspaceName, scope.RunID, in.Summary)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(cp)
	})

	type rollbackArgs struct {
		WorkspaceName string `json:"workspace_name" jsonschema:"Worktree name"`
		CheckpointID  string `json:"checkpoint_id" jsonschema:"Checkpoint ID to restore"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "workspace_rollback",
		Description: "Restore a worktree to an earlier git checkpoint.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in rollbackArgs) (*mcp.CallToolResult, any, error) {
		if err := s.cp.RollbackWorkspace(ctx, scope.ProjectID, in.WorkspaceName, in.CheckpointID); err != nil {
			return nil, nil, err
		}
		return jsonResult(map[string]any{"rolled_back": true, "checkpoint_id": in.CheckpointID})
	})

	type mergeArgs struct {
		WorkspaceName string `json:"workspace_name" jsonschema:"Worktree name to merge into base branch"`
		Strategy      string `json:"strategy,omitempty" jsonschema:"squash (default), ff, or merge"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "workspace_merge",
		Description: "Merge a worktree branch into the project base branch (or queue a pending merge approval if require_merge_approval is enabled).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mergeArgs) (*mcp.CallToolResult, any, error) {
		res, err := s.cp.MergeWorkspace(ctx, scope.ProjectID, in.WorkspaceName, scope.RunID, in.Strategy)
		if err != nil {
			return nil, nil, err
		}
		return jsonResult(res)
	})
}

// waitTimeout converts a requested fleet_wait timeout into a duration: values
// of zero or below mean the 300 s default, and values above 1800 s are clamped.
func waitTimeout(sec int) time.Duration {
	const defaultSec, maxSec = 300, 1800
	if sec <= 0 {
		sec = defaultSec
	}
	if sec > maxSec {
		sec = maxSec
	}
	return time.Duration(sec) * time.Second
}

func (s *Server) checkDelegatedRun(ctx context.Context, scope RunScope, runID string, cliOnly bool) error {
	run, err := s.store.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.SessionID != scope.SessionID || (run.Role != store.RoleWorker && (cliOnly || run.Role != store.RoleModelCall)) {
		return fmt.Errorf("delegated run %q: %w", runID, store.ErrNotFound)
	}
	return nil
}

func jsonResult(v any) (*mcp.CallToolResult, any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(b)},
		},
	}, nil, nil
}
