package store

import (
	"errors"
	"time"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrWorkspaceLock = errors.New("workspace is locked by another run")
	ErrConflict      = errors.New("conflict")
)

const (
	WorkspaceActive   = "active"
	WorkspaceMerged   = "merged"
	WorkspaceArchived = "archived"

	SessionIdle    = "idle"
	SessionRunning = "running"
	SessionError   = "error"

	RoleOrchestrator = "orchestrator"
	RoleWorker       = "worker"
	RoleModelCall    = "model_call"

	RunQueued    = "queued"
	RunRunning   = "running"
	RunCompleted = "completed"
	RunFailed    = "failed"
	RunCancelled = "cancelled"

	MemoryKindDecision = "decision"
	MemoryKindFact     = "fact"
	MemoryKindPitfall  = "pitfall"
	MemoryKindHandoff  = "handoff"
	MemoryKindTodo     = "todo"

	MemoryStatusDraft     = "draft"
	MemoryStatusCanonical = "canonical"
	MemoryStatusArchived  = "archived"

	MergeStatusPending  = "pending"
	MergeStatusApproved = "approved"
	MergeStatusRejected = "rejected"

	SettingLastActiveProjectID = "last_active_project_id"
)

type Project struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	RootPath            string `json:"root_path"`
	DefaultBranch       string `json:"default_branch"`
	DefaultOrchestrator string `json:"default_orchestrator"`
	// WatchPRs turns on the pull request watcher for this project's sessions.
	WatchPRs bool `json:"watch_prs"`
	// Paused stops every run in the project and refuses new ones until resumed.
	Paused    bool      `json:"paused"`
	CreatedAt time.Time `json:"created_at"`
}

type Workspace struct {
	ID         string    `json:"id"`
	ProjectID  string    `json:"project_id"`
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	Branch     string    `json:"branch"`
	BaseCommit string    `json:"base_commit"`
	IsMain     bool      `json:"is_main"`
	LockRunID  string    `json:"lock_run_id,omitempty"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
}

type Checkpoint struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	RunID       string    `json:"run_id,omitempty"`
	GitRef      string    `json:"git_ref"`
	CommitSHA   string    `json:"commit_sha"`
	DiffStat    string    `json:"diff_stat"`
	Summary     string    `json:"summary"`
	CreatedAt   time.Time `json:"created_at"`
}

type Session struct {
	ID                string `json:"id"`
	ProjectID         string `json:"project_id"`
	Title             string `json:"title"`
	OrchestratorAgent string `json:"orchestrator_agent"`
	OrchestratorModel string `json:"orchestrator_model,omitempty"`
	OrchestratorExtID string `json:"orchestrator_ext_id,omitempty"`
	Status            string `json:"status"`
	// Resolved is set by the user when the session needs nothing more.
	Resolved bool `json:"resolved"`
	// ParentSessionID links a fork or side quest to the session it came from.
	ParentSessionID string `json:"parent_session_id,omitempty"`
	// ForkCheckpointID and ForkWorkspaceID are set for a fork that started
	// from a checkpoint in a worktree of its own.
	ForkCheckpointID string `json:"fork_checkpoint_id,omitempty"`
	ForkWorkspaceID  string `json:"fork_workspace_id,omitempty"`
	// Kind is SessionKindProject for the project conversation, the one
	// session per project that routes work to the others; empty otherwise.
	Kind string `json:"kind,omitempty"`
	// SnoozedUntil hides the session from attention until that time.
	SnoozedUntil *time.Time `json:"snoozed_until,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type Run struct {
	ID          string     `json:"id"`
	SessionID   string     `json:"session_id"`
	WorkspaceID string     `json:"workspace_id"`
	ParentRunID string     `json:"parent_run_id,omitempty"`
	AgentID     string     `json:"agent_id"`
	Model       string     `json:"model,omitempty"`
	Role        string     `json:"role"`
	SafetyTier  string     `json:"safety_tier"`
	ExternalID  string     `json:"external_id,omitempty"`
	Status      string     `json:"status"`
	Prompt      string     `json:"prompt"`
	FinalOutput string     `json:"final_output,omitempty"`
	ErrorText   string     `json:"error_text,omitempty"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
}

type RunEvent struct {
	ID          int64     `json:"id"`
	RunID       string    `json:"run_id"`
	Seq         int       `json:"seq"`
	Kind        string    `json:"kind"`
	PayloadJSON string    `json:"payload_json"`
	CreatedAt   time.Time `json:"created_at"`
}

type MemoryEntry struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	WorkspaceID string    `json:"workspace_id,omitempty"`
	TopicKey    string    `json:"topic_key"`
	Kind        string    `json:"kind"`
	Status      string    `json:"status"`
	Content     string    `json:"content"`
	Tags        []string  `json:"tags"`
	AuthorAgent string    `json:"author_agent"`
	RunID       string    `json:"run_id,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type QuotaPool struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Provider    string `json:"provider"`
	PlanType    string `json:"plan_type"`
	SoftLimit5h int64  `json:"soft_limit_5h"`
	SoftLimit7d int64  `json:"soft_limit_7d"`
	ConfigJSON  string `json:"config_json"`
}

type UsageEvent struct {
	ID               int64     `json:"id"`
	PoolID           string    `json:"pool_id"`
	AgentID          string    `json:"agent_id"`
	Model            string    `json:"model,omitempty"`
	ProjectID        string    `json:"project_id,omitempty"`
	RunID            string    `json:"run_id,omitempty"`
	InputTokens      int64     `json:"input_tokens"`
	OutputTokens     int64     `json:"output_tokens"`
	ThinkingTokens   int64     `json:"thinking_tokens"`
	CacheReadTokens  int64     `json:"cache_read_tokens"`
	CacheWriteTokens int64     `json:"cache_write_tokens"`
	DurationMS       int64     `json:"duration_ms"`
	CreatedAt        time.Time `json:"created_at"`
}

type UsageTotals struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	ThinkingTokens   int64 `json:"thinking_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	TotalTokens      int64 `json:"total_tokens"`
	EventCount       int64 `json:"event_count"`
}

type QuotaSnapshot struct {
	ID             int64      `json:"id"`
	PoolID         string     `json:"pool_id"`
	WindowKind     string     `json:"window_kind"`
	UtilizationPct *float64   `json:"utilization_pct,omitempty"`
	ResetsAt       *time.Time `json:"resets_at,omitempty"`
	Source         string     `json:"source"`
	RawMetaJSON    string     `json:"raw_meta_json"`
	ObservedAt     time.Time  `json:"observed_at"`
}

type PendingMerge struct {
	ID          string     `json:"id"`
	ProjectID   string     `json:"project_id"`
	WorkspaceID string     `json:"workspace_id"`
	RunID       string     `json:"run_id,omitempty"`
	Strategy    string     `json:"strategy"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	ResolvedAt  *time.Time `json:"resolved_at,omitempty"`
}

// InteractiveLeasePrefix marks a workspace lock held by a person working in
// the worktree by hand (reeve worktree shell) rather than by an agent run.
const InteractiveLeasePrefix = "interactive_"

// InteractiveLease is a workspace write lock held for an interactive session.
type InteractiveLease struct {
	ID            string `json:"lease_id"`
	WorkspaceID   string `json:"workspace_id"`
	WorkspaceName string `json:"workspace_name"`
	Path          string `json:"path"`
	// Set by reeve attach: the conversation to resume interactively. A
	// session lease holds the session busy instead of locking a worktree.
	SessionID  string `json:"session_id,omitempty"`
	AgentID    string `json:"agent_id,omitempty"`
	Model      string `json:"model,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
}

// IsTerminalRunStatus reports whether a run with this status has finished.
func IsTerminalRunStatus(status string) bool {
	return status == RunCompleted || status == RunFailed || status == RunCancelled
}
