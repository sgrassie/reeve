package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stuart/mousagetes/internal/adapter"
	"github.com/stuart/mousagetes/internal/config"
	"github.com/stuart/mousagetes/internal/events"
	"github.com/stuart/mousagetes/internal/gitwt"
	"github.com/stuart/mousagetes/internal/mcpserver"
	"github.com/stuart/mousagetes/internal/models"
	"github.com/stuart/mousagetes/internal/quota"
	"github.com/stuart/mousagetes/internal/store"
)

type Coordinator struct {
	cfg      *config.Config
	store    *store.Store
	git      *gitwt.Manager
	bus      *events.Bus
	quota    *quota.Engine
	prober   *quota.Prober
	models   *models.Client
	mcp      *mcpserver.Server
	adapters map[string]adapter.AgentAdapter

	mu         sync.RWMutex
	mcpBaseURL string
	active     map[string]*activeRun

	// workerSlots caps concurrently executing worker runs. Orchestrator runs are
	// not capped: they may block on synchronous delegations, so capping them
	// could deadlock.
	workerSlots chan struct{}
}

// activeRun tracks an in-flight adapter invocation so cancellation can wait for
// the subprocess to exit before releasing workspace locks.
type activeRun struct {
	cancel    context.CancelFunc
	done      chan struct{}
	cancelled atomic.Bool
}

const (
	defaultRetentionDays     = 30
	minRetentionDays         = 8
	defaultMaxConcurrentRuns = 4
	// cancelWaitTimeout bounds how long CancelRun waits for an agent subprocess
	// to exit (adapters escalate SIGTERM to SIGKILL after 2s).
	cancelWaitTimeout = 15 * time.Second
)

func New(
	cfg *config.Config,
	st *store.Store,
	gitMgr *gitwt.Manager,
	bus *events.Bus,
	qe *quota.Engine,
	modelClient *models.Client,
	adapters map[string]adapter.AgentAdapter,
) *Coordinator {
	c := &Coordinator{
		cfg:        cfg,
		store:      st,
		git:        gitMgr,
		bus:        bus,
		quota:      qe,
		prober:     quota.NewProber(cfg, qe, modelClient),
		models:     modelClient,
		adapters:   adapters,
		mcpBaseURL: "http://" + cfg.Daemon.Listen + "/mcp",
		active:     make(map[string]*activeRun),
	}
	maxRuns := cfg.Daemon.MaxConcurrentRuns
	if maxRuns <= 0 {
		maxRuns = defaultMaxConcurrentRuns
	}
	c.workerSlots = make(chan struct{}, maxRuns)
	c.mcp = mcpserver.New(st, modelClient, c)
	return c
}

// ProbeQuotas runs all local CLI log probes and llama-server probes and publishes a quota update event.
func (c *Coordinator) ProbeQuotas(ctx context.Context) []quota.ProbeResult {
	results := c.prober.ProbeAll(ctx)
	c.bus.Publish("quota.updated", "", map[string]any{"results": results})
	return results
}

// StartQuotaProbeLoop probes immediately and then on interval until ctx is cancelled.
func (c *Coordinator) StartQuotaProbeLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 60 * time.Second
	}
	go func() {
		c.ProbeQuotas(ctx)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.ProbeQuotas(ctx)
			}
		}
	}()
}

// StartRetentionLoop prunes old run events, usage events and quota snapshots
// once at start-up and then daily, following daemon.event_retention_days.
func (c *Coordinator) StartRetentionLoop(ctx context.Context) {
	days := c.cfg.Daemon.EventRetentionDays
	if days < 0 {
		return
	}
	if days == 0 {
		days = defaultRetentionDays
	}
	if days < minRetentionDays {
		// Usage events feed the rolling 7-day quota windows.
		days = minRetentionDays
	}
	prune := func() {
		cutoff := time.Now().UTC().AddDate(0, 0, -days)
		stats, err := c.store.PruneBefore(ctx, cutoff)
		if err != nil {
			slog.Warn("retention prune failed", "err", err)
			return
		}
		if stats.RunEvents+stats.UsageEvents+stats.QuotaSnapshots > 0 {
			slog.Info("retention prune", "run_events", stats.RunEvents, "usage_events", stats.UsageEvents, "quota_snapshots", stats.QuotaSnapshots, "retention_days", days)
		}
	}
	go func() {
		prune()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				prune()
			}
		}
	}()
}

// SetMCPBaseURL overrides the base URL handed to spawned agents (e.g. when listening on an ephemeral port).
func (c *Coordinator) SetMCPBaseURL(baseURL string) {
	c.mu.Lock()
	c.mcpBaseURL = strings.TrimRight(baseURL, "/")
	c.mu.Unlock()
}

func (c *Coordinator) MCPServer() *mcpserver.Server { return c.mcp }
func (c *Coordinator) Store() *store.Store          { return c.store }
func (c *Coordinator) Bus() *events.Bus             { return c.bus }
func (c *Coordinator) Quota() *quota.Engine         { return c.quota }
func (c *Coordinator) Models() *models.Client       { return c.models }
func (c *Coordinator) Config() *config.Config       { return c.cfg }

func (c *Coordinator) RegisterAdapter(a adapter.AgentAdapter) {
	c.mu.Lock()
	c.adapters[a.ID()] = a
	c.mu.Unlock()
}

func (c *Coordinator) getAdapter(id string) (adapter.AgentAdapter, error) {
	c.mu.RLock()
	a, ok := c.adapters[id]
	c.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown agent adapter %q", id)
	}
	return a, nil
}

// EnsureProject discovers and registers a git repository and its main workspace.
func (c *Coordinator) EnsureProject(ctx context.Context, projectDir, orchAgent string) (*store.Project, *store.Workspace, error) {
	if orchAgent == "" {
		orchAgent = c.cfg.Daemon.DefaultOrchestrator
	}
	return c.git.EnsureProject(ctx, projectDir, orchAgent)
}

// CreateSession registers the git repo if needed and creates a new orchestrator session.
func (c *Coordinator) CreateSession(ctx context.Context, projectDir, title, orchAgent, orchModel string) (*store.Project, *store.Session, error) {
	if orchAgent == "" {
		orchAgent = c.cfg.Daemon.DefaultOrchestrator
	}
	if _, err := c.getAdapter(orchAgent); err != nil {
		return nil, nil, err
	}
	proj, _, err := c.git.EnsureProject(ctx, projectDir, orchAgent)
	if err != nil {
		return nil, nil, err
	}
	if title == "" {
		title = fmt.Sprintf("%s (%s)", proj.Name, time.Now().Format("15:04"))
	}
	sess, err := c.store.CreateSession(ctx, proj.ID, title, orchAgent, orchModel)
	if err != nil {
		return nil, nil, err
	}
	c.bus.Publish("session.created", sess.ID, sess)
	return proj, sess, nil
}

// SwitchOrchestrator changes the active primary orchestrator for a session mid-project.
func (c *Coordinator) SwitchOrchestrator(ctx context.Context, sessionID, newAgent, newModel string) (*store.Session, error) {
	if _, err := c.getAdapter(newAgent); err != nil {
		return nil, err
	}
	if err := c.store.UpdateSessionOrchestrator(ctx, sessionID, newAgent, newModel); err != nil {
		return nil, err
	}
	sess, err := c.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	c.bus.Publish("session.orchestrator_switched", sess.ID, sess)
	return sess, nil
}

// SendPrompt executes one orchestrator turn for a session using its active orchestrator adapter.
func (c *Coordinator) SendPrompt(ctx context.Context, sessionID, prompt string) (*store.Run, error) {
	sess, err := c.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	ad, err := c.getAdapter(sess.OrchestratorAgent)
	if err != nil {
		return nil, err
	}
	mainWS, err := c.store.GetWorkspaceByName(ctx, sess.ProjectID, "main")
	if err != nil {
		return nil, fmt.Errorf("lookup main workspace: %w", err)
	}

	_ = c.store.UpdateSessionState(ctx, sess.ID, store.SessionRunning, "")

	run, err := c.store.CreateRun(ctx, &store.Run{
		SessionID:   sess.ID,
		WorkspaceID: mainWS.ID,
		AgentID:     ad.ID(),
		Model:       sess.OrchestratorModel,
		Role:        store.RoleOrchestrator,
		SafetyTier:  config.SafetyReadOnly,
		Status:      store.RunRunning,
		Prompt:      prompt,
	})
	if err != nil {
		return nil, err
	}

	systemAppend := c.buildOrchestratorSystemBrief(ctx, sess)
	result, runErr := c.executeRun(ctx, ad, run, mainWS, sess.OrchestratorExtID, systemAppend)

	if runErr != nil {
		_ = c.store.UpdateSessionState(ctx, sess.ID, store.SessionError, "")
		return run, runErr
	}
	extID := ""
	if result != nil {
		extID = result.ExternalID
	}
	_ = c.store.UpdateSessionState(ctx, sess.ID, store.SessionIdle, extID)
	return c.store.GetRun(ctx, run.ID)
}

func (c *Coordinator) buildOrchestratorSystemBrief(ctx context.Context, sess *store.Session) string {
	var b strings.Builder
	b.WriteString("You are the primary orchestrator running inside Mousagetes.\n")
	b.WriteString("Use the `mousagetes` MCP tools (`fleet_list_agents`, `fleet_delegate`, `fleet_handoff`, `workspace_*`, `memory_*`, `model_complete`) to coordinate worker agents, manage git worktrees, and maintain canonical project memory.\n")
	if brief, err := c.store.ProjectBrief(ctx, sess.ProjectID, 3072); err == nil && brief != "" {
		b.WriteString("\n")
		b.WriteString(brief)
	}
	if wsList, err := c.store.ListWorkspaces(ctx, sess.ProjectID); err == nil && len(wsList) > 1 {
		b.WriteString("\n## Active Worktrees\n")
		for _, ws := range wsList {
			if ws.IsMain {
				continue
			}
			fmt.Fprintf(&b, "- `%s` (branch `%s`, status=%s, locked=%v)\n", ws.Name, ws.Branch, ws.Status, ws.LockRunID != "")
		}
	}
	return b.String()
}

// --- mcpserver.ControlPlane implementation ---

func (c *Coordinator) ListAgents(ctx context.Context) (any, error) {
	c.mu.RLock()
	adapters := make([]adapter.AgentAdapter, 0, len(c.adapters))
	for _, a := range c.adapters {
		adapters = append(adapters, a)
	}
	c.mu.RUnlock()

	health := make([]adapter.HealthStatus, 0, len(adapters))
	for _, a := range adapters {
		health = append(health, a.Health(ctx))
	}
	quotas, _ := c.quota.Summary(ctx)
	return map[string]any{
		"agents": health,
		"models": c.models.ListModels(),
		"quotas": quotas,
	}, nil
}

func (c *Coordinator) Delegate(ctx context.Context, scope mcpserver.RunScope, req mcpserver.DelegateInput) (any, error) {
	ad, err := c.getAdapter(req.Agent)
	if err != nil {
		return nil, err
	}
	proj, err := c.store.GetProject(ctx, scope.ProjectID)
	if err != nil {
		return nil, err
	}

	mode := req.WorkspaceMode
	if mode == "" {
		mode = "new_worktree"
	}
	safety := req.SafetyTier
	if safety == "" {
		if mode == "read_only" {
			safety = config.SafetyReadOnly
		} else {
			safety = config.SafetyWorktreeAuto
		}
	}

	var ws *store.Workspace
	needWriteLock := mode != "read_only" && safety != config.SafetyReadOnly

	switch mode {
	case "new_worktree":
		ws, err = c.git.CreateWorktree(ctx, proj, req.WorkspaceName)
		if err != nil {
			return nil, err
		}
	case "reuse_worktree":
		if req.WorkspaceName == "" {
			return nil, fmt.Errorf("workspace_name is required for workspace_mode=reuse_worktree")
		}
		ws, err = c.store.GetWorkspaceByName(ctx, proj.ID, req.WorkspaceName)
		if err != nil {
			return nil, err
		}
	case "read_only":
		name := req.WorkspaceName
		if name == "" {
			name = "main"
		}
		ws, err = c.store.GetWorkspaceByName(ctx, proj.ID, name)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("invalid workspace_mode %q", mode)
	}

	run, err := c.store.CreateRun(ctx, &store.Run{
		SessionID:   scope.SessionID,
		WorkspaceID: ws.ID,
		ParentRunID: scope.RunID,
		AgentID:     ad.ID(),
		Model:       req.Model,
		Role:        store.RoleWorker,
		SafetyTier:  safety,
		Status:      store.RunRunning,
		Prompt:      req.Prompt,
	})
	if err != nil {
		return nil, err
	}

	if needWriteLock {
		if err := c.store.AcquireWorkspaceLock(ctx, ws.ID, run.ID); err != nil {
			_ = c.store.UpdateRunStatus(ctx, run.ID, store.RunFailed, "", "", err.Error(), true)
			return nil, err
		}
	}

	brief, _ := c.store.ProjectBrief(ctx, proj.ID, 3072)
	runFn := func(runCtx context.Context) (*store.Run, error) {
		defer func() {
			if needWriteLock {
				_ = c.store.ReleaseWorkspaceLock(context.Background(), ws.ID, run.ID)
			}
		}()
		_, err := c.executeRun(runCtx, ad, run, ws, "", brief)
		if needWriteLock && !ws.IsMain {
			_, _ = c.git.Checkpoint(context.Background(), ws, run.ID, fmt.Sprintf("%s finished delegated task", ad.ID()))
		}
		updated, _ := c.store.GetRun(context.Background(), run.ID)
		return updated, err
	}

	if req.Async {
		go func() { _, _ = runFn(context.Background()) }()
		return map[string]any{
			"run_id":         run.ID,
			"workspace_name": ws.Name,
			"status":         store.RunRunning,
		}, nil
	}

	updated, err := runFn(ctx)
	if err != nil {
		return map[string]any{
			"run_id":         run.ID,
			"workspace_name": ws.Name,
			"status":         store.RunFailed,
			"error":          err.Error(),
		}, nil
	}
	return map[string]any{
		"run_id":         updated.ID,
		"workspace_name": ws.Name,
		"status":         updated.Status,
		"output":         updated.FinalOutput,
	}, nil
}

// Handoff checkpoints an existing worktree and starts a different agent inside that same worktree
// with a structured Handoff Packet describing previous runs, diffs, and worktree notes.
func (c *Coordinator) Handoff(ctx context.Context, scope mcpserver.RunScope, req mcpserver.HandoffInput) (any, error) {
	ad, err := c.getAdapter(req.ToAgent)
	if err != nil {
		return nil, err
	}
	ws, err := c.store.GetWorkspaceByName(ctx, scope.ProjectID, req.WorkspaceName)
	if err != nil {
		return nil, err
	}
	if ws.LockRunID != "" {
		return nil, fmt.Errorf("cannot hand off %q: %w (held by %s)", ws.Name, store.ErrWorkspaceLock, ws.LockRunID)
	}

	createCP := true
	if req.CreateCheckpoint != nil {
		createCP = *req.CreateCheckpoint
	}
	var cp *store.Checkpoint
	if createCP && !ws.IsMain {
		cp, err = c.git.Checkpoint(ctx, ws, scope.RunID, fmt.Sprintf("pre-handoff to %s", ad.ID()))
		if err != nil {
			return nil, fmt.Errorf("pre-handoff checkpoint: %w", err)
		}
	}

	packet, err := c.git.HandoffPacket(ctx, ws, req.Instruction)
	if err != nil {
		return nil, err
	}
	brief, _ := c.store.ProjectBrief(ctx, scope.ProjectID, 2048)
	systemAppend := strings.TrimSpace(brief + "\n\n" + packet)

	run, err := c.store.CreateRun(ctx, &store.Run{
		SessionID:   scope.SessionID,
		WorkspaceID: ws.ID,
		ParentRunID: scope.RunID,
		AgentID:     ad.ID(),
		Model:       req.Model,
		Role:        store.RoleWorker,
		SafetyTier:  config.SafetyWorktreeAuto,
		Status:      store.RunRunning,
		Prompt:      req.Instruction,
	})
	if err != nil {
		return nil, err
	}
	if err := c.store.AcquireWorkspaceLock(ctx, ws.ID, run.ID); err != nil {
		_ = c.store.UpdateRunStatus(ctx, run.ID, store.RunFailed, "", "", err.Error(), true)
		return nil, err
	}

	c.bus.PublishRunEvent(ctx, scope.SessionID, run.ID, "handoff", map[string]any{
		"workspace":     ws.Name,
		"to_agent":      ad.ID(),
		"checkpoint_id": checkpointID(cp),
	})

	runFn := func(runCtx context.Context) (*store.Run, error) {
		defer func() {
			_ = c.store.ReleaseWorkspaceLock(context.Background(), ws.ID, run.ID)
		}()
		_, err := c.executeRun(runCtx, ad, run, ws, "", systemAppend)
		if !ws.IsMain {
			_, _ = c.git.Checkpoint(context.Background(), ws, run.ID, fmt.Sprintf("%s completed handoff", ad.ID()))
		}
		updated, _ := c.store.GetRun(context.Background(), run.ID)
		return updated, err
	}

	if req.Async {
		go func() { _, _ = runFn(context.Background()) }()
		return map[string]any{
			"run_id":         run.ID,
			"workspace_name": ws.Name,
			"checkpoint_id":  checkpointID(cp),
			"status":         store.RunRunning,
		}, nil
	}

	updated, err := runFn(ctx)
	if err != nil {
		return map[string]any{
			"run_id":         run.ID,
			"workspace_name": ws.Name,
			"checkpoint_id":  checkpointID(cp),
			"status":         store.RunFailed,
			"error":          err.Error(),
		}, nil
	}
	return map[string]any{
		"run_id":         updated.ID,
		"workspace_name": ws.Name,
		"checkpoint_id":  checkpointID(cp),
		"status":         updated.Status,
		"output":         updated.FinalOutput,
	}, nil
}

func (c *Coordinator) TaskStatus(ctx context.Context, runID string) (any, error) {
	run, err := c.store.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	ws, _ := c.store.GetWorkspace(ctx, run.WorkspaceID)
	wsName := ""
	if ws != nil {
		wsName = ws.Name
	}
	return map[string]any{
		"run":            run,
		"workspace_name": wsName,
	}, nil
}

func (c *Coordinator) MessageWorker(ctx context.Context, scope mcpserver.RunScope, runID, message string) (any, error) {
	prev, err := c.store.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	ad, err := c.getAdapter(prev.AgentID)
	if err != nil {
		return nil, err
	}
	ws, err := c.store.GetWorkspace(ctx, prev.WorkspaceID)
	if err != nil {
		return nil, err
	}
	run, err := c.store.CreateRun(ctx, &store.Run{
		SessionID:   prev.SessionID,
		WorkspaceID: ws.ID,
		ParentRunID: scope.RunID,
		AgentID:     prev.AgentID,
		Model:       prev.Model,
		Role:        store.RoleWorker,
		SafetyTier:  prev.SafetyTier,
		Status:      store.RunRunning,
		Prompt:      message,
	})
	if err != nil {
		return nil, err
	}
	needLock := prev.SafetyTier != config.SafetyReadOnly
	if needLock {
		if err := c.store.AcquireWorkspaceLock(ctx, ws.ID, run.ID); err != nil {
			_ = c.store.UpdateRunStatus(ctx, run.ID, store.RunFailed, "", "", err.Error(), true)
			return nil, err
		}
		defer c.store.ReleaseWorkspaceLock(context.Background(), ws.ID, run.ID)
	}
	_, runErr := c.executeRun(ctx, ad, run, ws, prev.ExternalID, "")
	if needLock && !ws.IsMain {
		_, _ = c.git.Checkpoint(context.Background(), ws, run.ID, fmt.Sprintf("%s follow-up completed", ad.ID()))
	}
	updated, _ := c.store.GetRun(ctx, run.ID)
	if runErr != nil {
		return map[string]any{"run_id": run.ID, "status": store.RunFailed, "error": runErr.Error()}, nil
	}
	return map[string]any{"run_id": updated.ID, "status": updated.Status, "output": updated.FinalOutput}, nil
}

// CancelRun stops a run. For a live run it waits until the agent subprocess has
// exited before releasing the workspace lock, so no second writer can start in
// the same worktree while the old process is still alive.
func (c *Coordinator) CancelRun(ctx context.Context, runID string) error {
	run, err := c.store.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	c.mu.RLock()
	ar, live := c.active[runID]
	c.mu.RUnlock()
	if live {
		ar.cancelled.Store(true)
		ar.cancel()
		timer := time.NewTimer(cancelWaitTimeout)
		defer timer.Stop()
		select {
		case <-ar.done:
		case <-timer.C:
			return fmt.Errorf("run %s did not stop within %s; workspace lock retained", runID, cancelWaitTimeout)
		case <-ctx.Done():
			return fmt.Errorf("wait for run %s to stop: %w", runID, ctx.Err())
		}
	}
	if err := c.store.UpdateRunStatus(ctx, runID, store.RunCancelled, "", "", "cancelled", true); err != nil {
		return err
	}
	if err := c.store.ReleaseWorkspaceLock(ctx, run.WorkspaceID, runID); err != nil {
		return err
	}
	c.bus.PublishRunEvent(ctx, run.SessionID, runID, "status", map[string]any{"status": store.RunCancelled})
	return nil
}

func (c *Coordinator) ListWorkspaces(ctx context.Context, projectID string) ([]*store.Workspace, error) {
	return c.store.ListWorkspaces(ctx, projectID)
}

func (c *Coordinator) DiffWorkspace(ctx context.Context, projectID, workspaceName, against string) (string, string, error) {
	ws, err := c.store.GetWorkspaceByName(ctx, projectID, workspaceName)
	if err != nil {
		return "", "", err
	}
	return c.git.Diff(ctx, ws, against)
}

func (c *Coordinator) CheckpointWorkspace(ctx context.Context, projectID, workspaceName, runID, summary string) (*store.Checkpoint, error) {
	ws, err := c.store.GetWorkspaceByName(ctx, projectID, workspaceName)
	if err != nil {
		return nil, err
	}
	return c.git.Checkpoint(ctx, ws, runID, summary)
}

func (c *Coordinator) RollbackWorkspace(ctx context.Context, projectID, workspaceName, checkpointID string) error {
	ws, err := c.store.GetWorkspaceByName(ctx, projectID, workspaceName)
	if err != nil {
		return err
	}
	return c.git.Rollback(ctx, ws, checkpointID)
}

func (c *Coordinator) MergeWorkspace(ctx context.Context, projectID, workspaceName, runID, strategy string) (any, error) {
	if strategy == "" {
		strategy = "squash"
	}
	proj, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	ws, err := c.store.GetWorkspaceByName(ctx, projectID, workspaceName)
	if err != nil {
		return nil, err
	}
	if ws.LockRunID != "" {
		return nil, store.ErrWorkspaceLock
	}

	if c.cfg.Daemon.MergeApprovalRequired() {
		pm, err := c.store.CreatePendingMerge(ctx, proj.ID, ws.ID, runID, strategy)
		if err != nil {
			return nil, err
		}
		c.bus.Publish("merge.pending", "", pm)
		return map[string]any{
			"status":         "pending_approval",
			"merge_id":       pm.ID,
			"workspace_name": ws.Name,
			"strategy":       strategy,
			"message":        "Merge queued for user approval (require_merge_approval=true).",
		}, nil
	}

	sha, err := c.git.Merge(ctx, proj, ws, strategy)
	if err != nil {
		return nil, err
	}
	c.bus.Publish("workspace.merged", "", map[string]any{"workspace": ws.Name, "commit_sha": sha})
	return map[string]any{
		"status":         "merged",
		"workspace_name": ws.Name,
		"commit_sha":     sha,
	}, nil
}

func (c *Coordinator) ApproveMerge(ctx context.Context, mergeID string) (string, error) {
	pm, err := c.store.GetPendingMerge(ctx, mergeID)
	if err != nil {
		return "", err
	}
	if pm.Status != store.MergeStatusPending {
		return "", fmt.Errorf("merge %s is already %s", mergeID, pm.Status)
	}
	proj, err := c.store.GetProject(ctx, pm.ProjectID)
	if err != nil {
		return "", err
	}
	ws, err := c.store.GetWorkspace(ctx, pm.WorkspaceID)
	if err != nil {
		return "", err
	}
	sha, err := c.git.Merge(ctx, proj, ws, pm.Strategy)
	if err != nil {
		return "", err
	}
	if err := c.store.ResolvePendingMerge(ctx, pm.ID, store.MergeStatusApproved); err != nil {
		return "", err
	}
	c.bus.Publish("workspace.merged", "", map[string]any{"merge_id": pm.ID, "workspace": ws.Name, "commit_sha": sha})
	return sha, nil
}

func (c *Coordinator) RejectMerge(ctx context.Context, mergeID string) error {
	if err := c.store.ResolvePendingMerge(ctx, mergeID, store.MergeStatusRejected); err != nil {
		return err
	}
	c.bus.Publish("merge.rejected", "", map[string]any{"merge_id": mergeID})
	return nil
}

// executeRun registers a scoped MCP token, invokes the adapter, persists events/usage/rate-limits,
// and cleans up on exit.
func (c *Coordinator) executeRun(
	ctx context.Context,
	ad adapter.AgentAdapter,
	run *store.Run,
	ws *store.Workspace,
	resumeExtID string,
	systemAppend string,
) (*adapter.RunResult, error) {
	runCtx, cancel := context.WithCancel(ctx)
	ar := &activeRun{cancel: cancel, done: make(chan struct{})}
	c.mu.Lock()
	c.active[run.ID] = ar
	mcpBase := c.mcpBaseURL
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		delete(c.active, run.ID)
		c.mu.Unlock()
		c.bus.EndRun(run.ID)
		close(ar.done)
	}()

	if run.Role == store.RoleWorker {
		select {
		case c.workerSlots <- struct{}{}:
		default:
			c.bus.PublishRunEvent(ctx, run.SessionID, run.ID, "status", map[string]any{
				"status": "queued",
				"agent":  ad.ID(),
				"reason": "waiting for a free worker slot (daemon.max_concurrent_runs)",
			})
			select {
			case c.workerSlots <- struct{}{}:
			case <-runCtx.Done():
				err := runCtx.Err()
				_ = c.store.UpdateRunStatus(context.Background(), run.ID, store.RunCancelled, "", "", err.Error(), true)
				return nil, err
			}
		}
		defer func() { <-c.workerSlots }()
	}

	tok := c.mcp.RegisterRun(mcpserver.RunScope{
		ProjectID:     ws.ProjectID,
		SessionID:     run.SessionID,
		RunID:         run.ID,
		WorkspaceID:   ws.ID,
		WorkspacePath: ws.Path,
		AgentID:       ad.ID(),
		Role:          run.Role,
	})
	defer c.mcp.UnregisterRun(tok)

	c.bus.PublishRunEvent(ctx, run.SessionID, run.ID, "status", map[string]any{
		"status":    store.RunRunning,
		"agent":     ad.ID(),
		"workspace": ws.Name,
		"role":      run.Role,
	})

	start := time.Now()
	res, err := ad.Run(runCtx, adapter.RunRequest{
		RunID:            run.ID,
		Prompt:           run.Prompt,
		WorkDir:          ws.Path,
		Model:            run.Model,
		SafetyTier:       run.SafetyTier,
		ResumeExternalID: resumeExtID,
		MCPURL:           mcpBase + "/" + tok,
		MCPToken:         tok,
		SystemAppend:     systemAppend,
		EnsureExclude:    c.git.EnsurePrivateExclude,
	}, func(ev adapter.StreamEvent) {
		c.bus.PublishRunEvent(context.Background(), run.SessionID, run.ID, ev.Kind, ev)
		if ev.RateLimit != nil && ad.Pool() != "" {
			_ = c.quota.RecordSnapshot(context.Background(), store.QuotaSnapshot{
				PoolID:         ad.Pool(),
				WindowKind:     ev.RateLimit.WindowKind,
				UtilizationPct: ev.RateLimit.UtilizationPct,
				ResetsAt:       ev.RateLimit.ResetsAt,
				Source:         ev.RateLimit.Source,
				RawMetaJSON:    ev.RateLimit.RawMetaJSON,
			})
			c.bus.Publish("quota.updated", run.SessionID, map[string]any{"pool_id": ad.Pool()})
		}
	})
	durMS := time.Since(start).Milliseconds()

	if res != nil {
		if ad.Pool() != "" && (res.Usage.InputTokens > 0 || res.Usage.OutputTokens > 0 || res.Usage.ThinkingTokens > 0) {
			_ = c.quota.RecordUsage(context.Background(), store.UsageEvent{
				PoolID:           ad.Pool(),
				AgentID:          ad.ID(),
				Model:            run.Model,
				ProjectID:        ws.ProjectID,
				RunID:            run.ID,
				InputTokens:      res.Usage.InputTokens,
				OutputTokens:     res.Usage.OutputTokens,
				ThinkingTokens:   res.Usage.ThinkingTokens,
				CacheReadTokens:  res.Usage.CacheReadTokens,
				CacheWriteTokens: res.Usage.CacheWriteTokens,
				DurationMS:       durMS,
			})
			c.bus.Publish("quota.updated", run.SessionID, map[string]any{"pool_id": ad.Pool()})
		}
		for _, rl := range res.RateLimits {
			if ad.Pool() != "" {
				_ = c.quota.RecordSnapshot(context.Background(), store.QuotaSnapshot{
					PoolID:         ad.Pool(),
					WindowKind:     rl.WindowKind,
					UtilizationPct: rl.UtilizationPct,
					ResetsAt:       rl.ResetsAt,
					Source:         rl.Source,
					RawMetaJSON:    rl.RawMetaJSON,
				})
			}
		}
	}

	if err == nil && ar.cancelled.Load() {
		// The process finished inside the termination grace window; the user's
		// cancellation still wins.
		err = context.Canceled
	}
	if err != nil {
		status := store.RunFailed
		if errors.Is(err, context.Canceled) || ar.cancelled.Load() {
			status = store.RunCancelled
		}
		extID := ""
		if res != nil {
			extID = res.ExternalID
		}
		if uerr := c.store.UpdateRunStatus(context.Background(), run.ID, status, extID, "", err.Error(), true); uerr != nil {
			slog.Warn("record run failure", "run_id", run.ID, "err", uerr)
		}
		c.bus.PublishRunEvent(context.Background(), run.SessionID, run.ID, "error", map[string]any{"error": err.Error()})
		return res, err
	}

	extID, out := "", ""
	if res != nil {
		extID = res.ExternalID
		out = res.FinalOutput
	}
	if uerr := c.store.UpdateRunStatus(context.Background(), run.ID, store.RunCompleted, extID, out, "", true); uerr != nil {
		slog.Warn("record run completion", "run_id", run.ID, "err", uerr)
	}
	c.bus.PublishRunEvent(context.Background(), run.SessionID, run.ID, "status", map[string]any{
		"status": store.RunCompleted,
		"agent":  ad.ID(),
	})
	return res, nil
}

func checkpointID(cp *store.Checkpoint) string {
	if cp == nil {
		return ""
	}
	return cp.ID
}
