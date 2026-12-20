package api

import (
	"github.com/stuart/reeve/internal/attention"
	"net/http"
	"reflect"
	"sync"

	"github.com/stuart/reeve/internal/apischema"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/web"
)

// SchemaVersion is the version of the HTTP/JSON API in the OpenAPI document.
const SchemaVersion = "1"

// route is one endpoint of the JSON API: its description for the schema and
// the handler that serves it. The table below is the single place routes are
// declared, so the mux and the generated schema cannot drift apart.
type route struct {
	apischema.Route
	handler http.HandlerFunc
}

func typeOf[T any]() reflect.Type { return reflect.TypeFor[T]() }

func q(name, description string) apischema.Param {
	return apischema.Param{Name: name, Description: description}
}

func required(name, description string) apischema.Param {
	return apischema.Param{Name: name, Description: description, Required: true}
}

func (s *Server) apiRoutes() []route {
	r := func(method, path, summary string, req, resp reflect.Type, h http.HandlerFunc, opts ...func(*route)) route {
		rt := route{Route: apischema.Route{Method: method, Path: path, Summary: summary, Request: req, Response: resp}, handler: h}
		for _, o := range opts {
			o(&rt)
		}
		return rt
	}
	created := func(rt *route) { rt.Status = http.StatusCreated }
	query := func(params ...apischema.Param) func(*route) {
		return func(rt *route) { rt.Query = params }
	}
	stream := func(rt *route) { rt.Stream = true }
	binary := func(rt *route) { rt.Binary = true }
	noContent := func(rt *route) { rt.Status = http.StatusNoContent }
	projectID := required("project_id", "Project ID")

	return []route{
		// Live SSE stream for the TUI and the Vue 3 web UI.
		r("GET", "/api/v1/events", "Stream live events (server-sent events)", nil, typeOf[events.Envelope](), s.handleSSE,
			stream, query(q("session_id", "Only events for this session, plus events with no session"))),

		// Health, bootstrap, fleet and schema.
		r("GET", "/api/v1/bootstrap", "Defaults the web UI starts from", nil, typeOf[BootstrapResponse](), s.handleBootstrap),
		r("GET", "/api/v1/health", "Daemon status and the agent fleet", nil, typeOf[HealthResponse](), s.handleHealth),
		r("GET", "/api/v1/attention", "Which sessions and projects need the user now", nil, typeOf[attention.Snapshot](), s.handleAttention),
		r("GET", "/api/v1/schema", "This OpenAPI document", nil, typeOf[map[string]any](), s.handleSchema),

		// Projects and sessions.
		r("GET", "/api/v1/fs/browse", "List the directories in a folder", nil, typeOf[BrowseResponse](), s.handleBrowseFS,
			query(q("path", "Folder to list; defaults to the parent of the daemon's project directory"), q("show_hidden", "true to include dot directories"))),
		r("GET", "/api/v1/projects", "List projects", nil, typeOf[ProjectListResponse](), s.handleListProjects),
		r("POST", "/api/v1/projects", "Add a project", typeOf[AddProjectRequest](), typeOf[AddProjectResponse](), s.handleAddProject, created),
		r("GET", "/api/v1/projects/{id}/instructions", "Get a project's instructions", nil, typeOf[InstructionsResponse](), s.handleGetInstructions,
			query(q("version", "A past version; omit for the latest"))),
		r("PUT", "/api/v1/projects/{id}/instructions", "Save a new version of a project's instructions", typeOf[UpdateInstructionsRequest](), typeOf[InstructionsResponse](), s.handleUpdateInstructions),
		r("GET", "/api/v1/projects/{id}/instructions/versions", "List every version of a project's instructions", nil, typeOf[InstructionVersionsResponse](), s.handleListInstructionVersions),
		r("POST", "/api/v1/projects/{id}/chat", "Get the project chat, the coordinator conversation above the project's sessions, creating it the first time", nil, typeOf[SessionResponse](), s.handleProjectChat),
		r("GET", "/api/v1/projects/{id}/reports", "List the session updates queued for the project chat", nil, typeOf[ReportListResponse](), s.handleListReports,
			query(q("limit", "Keep only the newest this many (default 50)"))),
		r("PUT", "/api/v1/projects/{id}/pr-watching", "Turn pull request watching on or off for a project", typeOf[SetPRWatchingRequest](), typeOf[ProjectResponse](), s.handleSetPRWatching),
		r("GET", "/api/v1/prs", "List watched pull requests", nil, typeOf[PRWatchListResponse](), s.handleListPRWatches,
			query(q("project_id", "Project ID"), q("session_id", "Session ID"), q("active", "true for active watches only"))),
		r("POST", "/api/v1/sessions/{id}/prs", "Watch a pull request for a session", typeOf[WatchPRRequest](), typeOf[PRWatchResponse](), s.handleWatchPR, created),
		r("POST", "/api/v1/prs/{id}/unwatch", "Stop watching a pull request", nil, typeOf[PRWatchResponse](), s.handleUnwatchPR),
		r("GET", "/api/v1/projects/{id}/outputs", "List a project's outputs", nil, typeOf[OutputsResponse](), s.handleListOutputs),
		r("POST", "/api/v1/projects/{id}/outputs", "Save a file to a project's outputs", typeOf[UploadOutputRequest](), typeOf[OutputResponse](), s.handleUploadOutput, created),
		r("GET", "/api/v1/projects/{id}/outputs/file", "Download an output", nil, nil, s.handleDownloadOutput,
			binary, query(required("path", "The output's path"))),
		r("DELETE", "/api/v1/projects/{id}/outputs/file", "Delete an output", nil, nil, s.handleDeleteOutput,
			query(required("path", "The output's path")), noContent),
		r("PUT", "/api/v1/projects/{id}/pause", "Pause a project, cancelling its runs, or resume it", typeOf[PauseProjectRequest](), typeOf[ProjectResponse](), s.handlePauseProject),
		r("PUT", "/api/v1/projects/active", "Set the active project", typeOf[SetActiveProjectRequest](), typeOf[SetActiveProjectResponse](), s.handleSetActiveProject),
		r("GET", "/api/v1/sessions", "List a project's sessions", nil, typeOf[SessionListResponse](), s.handleListSessions, query(projectID)),
		r("POST", "/api/v1/sessions", "Create a session", typeOf[CreateSessionRequest](), typeOf[CreateSessionResponse](), s.handleCreateSession, created),
		r("GET", "/api/v1/sessions/{id}", "Get a session and its runs", nil, typeOf[SessionDetailResponse](), s.handleGetSession),
		r("POST", "/api/v1/sessions/{id}/recommend", "Recommend agents for a task", typeOf[PromptRequest](), typeOf[coordinator.Recommendation](), s.handleRecommend),
		r("POST", "/api/v1/sessions/{id}/prompt", "Send a prompt to the orchestrator and wait for the run", typeOf[PromptRequest](), typeOf[RunResponse](), s.handleSendPrompt),
		r("GET", "/api/v1/decisions", "List decisions agents put to the user", nil, typeOf[DecisionListResponse](), s.handleListDecisions,
			query(q("session_id", "Only this session's decisions"), q("project_id", "Only this project's decisions"),
				q("status", "open or answered"))),
		r("POST", "/api/v1/decisions/{id}/answer", "Answer a decision; the orchestrator hears it on its next turn", typeOf[AnswerDecisionRequest](), typeOf[DecisionResponse](), s.handleAnswerDecision),
		r("POST", "/api/v1/sessions/{id}/resolve", "Mark a session resolved, or reopen it", typeOf[ResolveSessionRequest](), typeOf[SessionResponse](), s.handleResolveSession),
		r("POST", "/api/v1/sessions/{id}/snooze", "Snooze a session until a time, or end its snooze", typeOf[SnoozeSessionRequest](), typeOf[SessionResponse](), s.handleSnoozeSession),
		r("POST", "/api/v1/sessions/{id}/fork", "Start a side quest, or fork from a checkpoint into a new worktree", typeOf[ForkSessionRequest](), typeOf[ForkSessionResponse](), s.handleForkSession, created),
		r("POST", "/api/v1/sessions/{id}/orchestrator", "Switch a session's orchestrator", typeOf[SwitchOrchestratorRequest](), typeOf[SessionResponse](), s.handleSwitchOrchestrator),

		// Runs.
		r("GET", "/api/v1/runs", "List active runs across all sessions", nil, typeOf[RunListResponse](), s.handleListRuns,
			query(required("status", "Must be active (queued or running)"))),
		r("GET", "/api/v1/runs/{id}", "Get a run", nil, typeOf[RunResponse](), s.handleGetRun),
		r("GET", "/api/v1/runs/{id}/events", "List a run's stored events", nil, typeOf[RunEventListResponse](), s.handleGetRunEvents),
		r("POST", "/api/v1/runs/{id}/cancel", "Cancel a run", nil, typeOf[CancelRunResponse](), s.handleCancelRun),

		// Workspaces, handoffs and merges.
		r("GET", "/api/v1/workspaces", "List a project's workspaces", nil, typeOf[WorkspaceListResponse](), s.handleListWorkspaces, query(projectID)),
		r("GET", "/api/v1/workspaces/{id}/diff", "Diff a workspace", nil, typeOf[WorkspaceDiffResponse](), s.handleWorkspaceDiff,
			query(q("against", "base (default) or a ref to diff against"))),
		r("POST", "/api/v1/workspaces/{id}/handoff", "Hand a workspace to another agent", typeOf[HandoffRequest](), typeOf[HandoffResponse](), s.handleWorkspaceHandoff),
		r("GET", "/api/v1/workspaces/{id}/checkpoints", "List a workspace's checkpoints", nil, typeOf[CheckpointListResponse](), s.handleListCheckpoints),
		r("POST", "/api/v1/workspaces/{id}/checkpoints", "Save a checkpoint", typeOf[CreateCheckpointRequest](), typeOf[CheckpointResponse](), s.handleCreateCheckpoint, created),
		r("GET", "/api/v1/workspaces/{id}/checkpoints/diff", "Compare a checkpoint with another or with the live workspace", nil, typeOf[DiffResponse](), s.handleCheckpointDiff,
			query(required("from", "Checkpoint ID"), q("to", "Checkpoint ID; omit for the live workspace"))),
		r("POST", "/api/v1/workspaces/{id}/rollback", "Roll a workspace back to a checkpoint", typeOf[RollbackRequest](), typeOf[RollbackResponse](), s.handleWorkspaceRollback),
		r("POST", "/api/v1/workspaces/{id}/interactive", "Lock a worktree for working in it by hand", nil, typeOf[InteractiveLeaseResponse](), s.handleBeginInteractive, created),
		r("POST", "/api/v1/workspaces/{id}/interactive/{lease}/end", "Checkpoint hand-made changes and release an interactive lease", nil, typeOf[EndInteractiveResponse](), s.handleEndInteractive),
		r("POST", "/api/v1/attach/{id}", "Prepare to resume a session's or worker run's conversation interactively", nil, typeOf[InteractiveLeaseResponse](), s.handleBeginAttach, created),
		r("GET", "/api/v1/merges", "List merges", nil, typeOf[MergeListResponse](), s.handleListMerges,
			query(q("project_id", "Project ID"), q("status", "pending, merged or rejected"))),
		r("POST", "/api/v1/merges/{id}/approve", "Approve a pending merge", nil, typeOf[ApproveMergeResponse](), s.handleApproveMerge),
		r("POST", "/api/v1/merges/{id}/reject", "Reject a pending merge", nil, typeOf[RejectMergeResponse](), s.handleRejectMerge),

		// Shared project memory.
		r("GET", "/api/v1/memory", "List or search project memory", nil, typeOf[MemoryListResponse](), s.handleListOrSearchMemory,
			query(projectID, q("q", "Full-text search query"), q("kind", "Entry kind"), q("status", "draft, canonical or archived"))),
		r("POST", "/api/v1/memory", "Write a canonical memory entry", typeOf[PutMemoryRequest](), typeOf[MemoryEntryResponse](), s.handlePutMemory, created),
		r("POST", "/api/v1/memory/{id}/promote", "Change a memory entry's status", typeOf[PromoteMemoryRequest](), typeOf[MemoryEntryResponse](), s.handlePromoteMemory),

		// Workflow templates.
		r("GET", "/api/v1/templates", "List the workflow templates for a project, or the global ones", nil, typeOf[TemplateListResponse](), s.handleListTemplates,
			query(q("project_id", "Project ID; omit for the global templates"))),
		r("POST", "/api/v1/templates/{name}/render", "Render a template into an orchestrator prompt", typeOf[RenderTemplateRequest](), typeOf[RenderTemplateResponse](), s.handleRenderTemplate),

		// Quotas and local model probes.
		r("GET", "/api/v1/quota", "Quota pools and local offload", nil, typeOf[QuotaSummaryResponse](), s.handleQuotaSummary),
		r("POST", "/api/v1/quota/probe", "Probe every quota pool", nil, typeOf[QuotaProbeResponse](), s.handleQuotaProbe),
		r("POST", "/api/v1/quota/{pool}/calibrate", "Set a quota window's reset time", typeOf[CalibrateQuotaRequest](), typeOf[CalibrateQuotaResponse](), s.handleQuotaCalibrate),
		r("POST", "/api/v1/models/{alias}/probe", "Probe a local llama-server model", nil, typeOf[ModelProbeResponse](), s.handleModelProbe),
	}
}

func (s *Server) routes() {
	// Scoped MCP server for orchestrator and worker runs.
	if s.coord != nil {
		s.mux.Handle("/mcp/", s.coord.MCPServer())
	}
	for _, rt := range s.apiRoutes() {
		s.mux.HandleFunc(rt.Method+" "+rt.Path, rt.handler)
	}
	// Embedded Vue 3 SPA fallback.
	if distFS, err := web.FS(); err == nil {
		s.mux.Handle("/", spaHandler(distFS))
	}
}

// Routes describes every JSON API endpoint.
func Routes() []apischema.Route {
	table := (&Server{}).apiRoutes()
	out := make([]apischema.Route, len(table))
	for i, rt := range table {
		out[i] = rt.Route
	}
	return out
}

// Schema builds the API model the OpenAPI document and TypeScript types are
// written from.
func Schema() (*apischema.Doc, error) {
	return apischema.Build("Reeve daemon API", SchemaVersion, Routes())
}

var (
	openAPIOnce sync.Once
	openAPIDoc  []byte
	openAPIErr  error
)

// openAPIBytes renders the OpenAPI document once; routes and types are fixed
// at build time. (A sync.OnceValues variable would form an initialisation
// cycle through the route table, which refers to handleSchema.)
func openAPIBytes() ([]byte, error) {
	openAPIOnce.Do(func() {
		doc, err := Schema()
		if err != nil {
			openAPIErr = err
			return
		}
		openAPIDoc, openAPIErr = doc.OpenAPI()
	})
	return openAPIDoc, openAPIErr
}

func (s *Server) handleSchema(w http.ResponseWriter, r *http.Request) {
	b, err := openAPIBytes()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}
