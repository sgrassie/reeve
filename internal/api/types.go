package api

import (
	"github.com/stuart/reeve/internal/config"
	"time"

	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

// The request and response bodies of the HTTP/JSON API. The OpenAPI document
// and web/src/api.generated.ts are generated from these types, so a field
// added here reaches both; see routes.go.

type BootstrapResponse struct {
	DefaultProjectDir    string `json:"default_project_dir"`
	DefaultOrchestrator  string `json:"default_orchestrator"`
	RequireMergeApproval bool   `json:"require_merge_approval"`
	LastActiveProjectID  string `json:"last_active_project_id"`
}

type HealthResponse struct {
	Status string            `json:"status"`
	Fleet  coordinator.Fleet `json:"fleet"`
}

type BrowseEntry struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsGitRepo bool   `json:"is_git_repo"`
}

type BrowseResponse struct {
	Path      string        `json:"path"`
	Parent    string        `json:"parent"`
	Home      string        `json:"home"`
	IsGitRepo bool          `json:"is_git_repo"`
	Entries   []BrowseEntry `json:"entries"`
}

type ProjectListResponse struct {
	Projects []*store.Project `json:"projects"`
}

type InstructionsResponse struct {
	Instructions *store.Instructions `json:"instructions"`
	// MaxBytes is the size limit for the body.
	MaxBytes int `json:"max_bytes"`
}

type UpdateInstructionsRequest struct {
	// Body replaces the instructions; empty clears them.
	Body string `json:"body"`
	// BaseVersion is the version the edit started from (0 for none). If
	// another edit has landed since, the request fails with 409.
	BaseVersion int `json:"base_version"`
}

type InstructionVersionsResponse struct {
	Versions []*store.Instructions `json:"versions"`
}

type ReportListResponse struct {
	// Reports are oldest first.
	Reports []*store.SessionReport `json:"reports"`
}

type ProjectResponse struct {
	Project *store.Project `json:"project"`
}

type SetPRWatchingRequest struct {
	// Enabled turns pull request watching on or off for the project.
	Enabled bool `json:"enabled"`
}

type WatchPRRequest struct {
	// PR is a GitHub pull request URL or owner/repo#number.
	PR string `json:"pr"`
}

type PRWatchResponse struct {
	Watch *store.PRWatch `json:"watch"`
}

type PRWatchListResponse struct {
	Watches []*store.PRWatch `json:"watches"`
}

type SnoozeSessionRequest struct {
	// Until is an RFC 3339 time in the future; empty ends the snooze.
	Until string `json:"until,omitempty"`
}

type PauseProjectRequest struct {
	// Paused true cancels the project's runs and refuses new ones; false resumes.
	Paused bool `json:"paused"`
}

type AddProjectRequest struct {
	RootPath     string `json:"root_path"`
	Orchestrator string `json:"orchestrator,omitempty"`
}

type AddProjectResponse struct {
	Project   *store.Project   `json:"project"`
	Workspace *store.Workspace `json:"workspace"`
}

type SetActiveProjectRequest struct {
	ProjectID string `json:"project_id"`
}

type SetActiveProjectResponse struct {
	ActiveProjectID string         `json:"active_project_id"`
	Project         *store.Project `json:"project"`
}

type SessionListResponse struct {
	Sessions []*store.Session `json:"sessions"`
}

type CreateSessionRequest struct {
	ProjectDir   string `json:"project_dir"`
	Title        string `json:"title,omitempty"`
	Orchestrator string `json:"orchestrator,omitempty"`
	Model        string `json:"model,omitempty"`
}

type CreateSessionResponse struct {
	Project *store.Project `json:"project"`
	Session *store.Session `json:"session"`
}

type SessionDetailResponse struct {
	Session *store.Session `json:"session"`
	Runs    []*store.Run   `json:"runs"`
	// Checklist is the orchestrator's latest progress checklist, if any.
	Checklist *store.Checklist `json:"checklist,omitempty"`
}

type SessionResponse struct {
	Session *store.Session `json:"session"`
}

type PromptRequest struct {
	Prompt string `json:"prompt"`
	// Async returns the running run at once instead of holding the request
	// open for the whole turn (prompt endpoint only).
	Async bool `json:"async,omitempty"`
}

type DecisionListResponse struct {
	Decisions []*store.Decision `json:"decisions"`
}

type DecisionResponse struct {
	Decision *store.Decision `json:"decision"`
}

type AnswerDecisionRequest struct {
	// Option is the index (from 0) of the chosen option.
	Option int `json:"option"`
}

type ResolveSessionRequest struct {
	// Resolved is true to resolve the session and false to reopen it.
	Resolved bool `json:"resolved"`
}

type SwitchOrchestratorRequest struct {
	Agent string `json:"agent"`
	Model string `json:"model,omitempty"`
}

type RunListResponse struct {
	Runs []*store.Run `json:"runs"`
}

type RunResponse struct {
	Run *store.Run `json:"run"`
}

type RunEventListResponse struct {
	Events []*store.RunEvent `json:"events"`
}

type CancelRunResponse struct {
	Cancelled bool `json:"cancelled"`
}

type WorkspaceListResponse struct {
	Workspaces []*store.Workspace `json:"workspaces"`
}

type WorkspaceDiffResponse struct {
	Workspace string `json:"workspace"`
	Stat      string `json:"stat"`
	Patch     string `json:"patch"`
}

type DiffResponse struct {
	Stat  string `json:"stat"`
	Patch string `json:"patch"`
}

type HandoffRequest struct {
	SessionID   string `json:"session_id"`
	ToAgent     string `json:"to_agent"`
	Model       string `json:"model,omitempty"`
	Instruction string `json:"instruction"`
	Async       bool   `json:"async,omitempty"`
}

// HandoffResponse describes the worker run a handoff started. Output and
// Error are set once a synchronous handoff has finished.
type HandoffResponse struct {
	RunID         string `json:"run_id"`
	WorkspaceName string `json:"workspace_name"`
	Status        string `json:"status"`
	CheckpointID  string `json:"checkpoint_id"`
	Output        string `json:"output,omitempty"`
	Error         string `json:"error,omitempty"`
}

type CheckpointListResponse struct {
	Checkpoints []*store.Checkpoint `json:"checkpoints"`
}

type CreateCheckpointRequest struct {
	Summary string `json:"summary,omitempty"`
}

type ForkSessionRequest struct {
	// Title names the new session. Omitted, Reeve names it after the parent.
	Title string `json:"title,omitempty"`
	// CheckpointID, when set, starts the fork in a new worktree holding that
	// checkpoint's files. Omitted, the new session is a side quest with no
	// worktree of its own.
	CheckpointID string `json:"checkpoint_id,omitempty"`
}

type ForkSessionResponse struct {
	Session *store.Session `json:"session"`
	// Workspace is the fork's new worktree; absent for a side quest.
	Workspace *store.Workspace `json:"workspace,omitempty"`
}

type CheckpointResponse struct {
	Checkpoint *store.Checkpoint `json:"checkpoint"`
}

type InteractiveLeaseResponse struct {
	Lease *store.InteractiveLease `json:"lease"`
}

// EndInteractiveResponse carries the checkpoint saved for hand-made changes;
// it is omitted when nothing changed.
type EndInteractiveResponse struct {
	Checkpoint *store.Checkpoint `json:"checkpoint,omitempty"`
}

type RollbackRequest struct {
	CheckpointID string `json:"checkpoint_id"`
}

type RollbackResponse struct {
	RolledBack bool `json:"rolled_back"`
}

type MergeListResponse struct {
	Merges []*store.PendingMerge `json:"merges"`
}

type ApproveMergeResponse struct {
	Approved  bool   `json:"approved"`
	CommitSHA string `json:"commit_sha"`
}

type RejectMergeResponse struct {
	Rejected bool `json:"rejected"`
}

type MemoryListResponse struct {
	Entries []*store.MemoryEntry `json:"entries"`
}

type PutMemoryRequest struct {
	ProjectID string   `json:"project_id"`
	TopicKey  string   `json:"topic_key"`
	Kind      string   `json:"kind"`
	Content   string   `json:"content"`
	Tags      []string `json:"tags,omitempty"`
}

type PromoteMemoryRequest struct {
	Status string `json:"status"`
}

type MemoryEntryResponse struct {
	Entry *store.MemoryEntry `json:"entry"`
}

type QuotaSummaryResponse struct {
	Pools   []quota.PoolStatus              `json:"pools"`
	Offload map[string]quota.OffloadSummary `json:"offload"`
}

type QuotaProbeResponse struct {
	Results []quota.ProbeResult `json:"results"`
	Pools   []quota.PoolStatus  `json:"pools"`
}

// CalibrateQuotaRequest sets a window's reset time, either absolutely
// (resets_at, RFC 3339) or relative to now (resets_in, a Go duration).
type CalibrateQuotaRequest struct {
	WindowKind     string   `json:"window_kind"`
	ResetsIn       string   `json:"resets_in,omitempty"`
	ResetsAt       string   `json:"resets_at,omitempty"`
	UtilizationPct *float64 `json:"utilization_pct,omitempty"`
}

type CalibrateQuotaResponse struct {
	PoolID   string    `json:"pool_id"`
	ResetsAt time.Time `json:"resets_at"`
}

type ModelProbeResponse struct {
	Meta map[string]any `json:"meta"`
}

type TemplateListResponse struct {
	Templates []config.NamedTemplate `json:"templates"`
}

type RenderTemplateRequest struct {
	ProjectID     string `json:"project_id,omitempty"`
	Extra         string `json:"extra,omitempty"`
	WorkspaceName string `json:"workspace_name,omitempty"`
}

type RenderTemplateResponse struct {
	Prompt string `json:"prompt"`
}

// OutputsResponse lists a project's outputs.
type OutputsResponse struct {
	Outputs []*store.Output `json:"outputs"`
	// Dir is the project's outputs folder on the daemon's machine.
	Dir          string `json:"dir"`
	MaxFileBytes int    `json:"max_file_bytes"`
}

// OutputResponse is one saved output.
type OutputResponse struct {
	Output *store.Output `json:"output"`
}

// UploadOutputRequest saves a file to the project's outputs.
type UploadOutputRequest struct {
	// Path is slash-separated, relative to the outputs folder.
	Path          string `json:"path"`
	ContentBase64 string `json:"content_base64"`
}
