package coordinator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

var ErrSessionBusy = errors.New("orchestrator session is busy")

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

	mu             sync.RWMutex
	mcpBaseURL     string
	cancels        map[string]context.CancelFunc
	activeSessions map[string]struct{}
	projectMergeMu map[string]*sync.Mutex

	// baseCtx is the parent of every run's cancellation; Shutdown cancels it.
	// runs counts live run contexts. shuttingDown (guarded by mu) stops new
	// runs from joining runs once Shutdown has started waiting on it.
	baseCtx      context.Context
	baseCancel   context.CancelFunc
	runs         sync.WaitGroup
	shuttingDown bool

	// workerSlots caps concurrently executing worker runs. Orchestrator runs are
	// not capped: they may block on synchronous delegations, so capping them
	// could deadlock.
	workerSlots chan struct{}
}

const (
	defaultRetentionDays     = 30
	minRetentionDays         = 8
	defaultMaxConcurrentRuns = 4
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
		cfg:            cfg,
		store:          st,
		git:            gitMgr,
		bus:            bus,
		quota:          qe,
		prober:         quota.NewProber(cfg, qe, modelClient),
		models:         modelClient,
		adapters:       adapters,
		mcpBaseURL:     "http://" + cfg.Daemon.Listen + "/mcp",
		cancels:        make(map[string]context.CancelFunc),
		activeSessions: make(map[string]struct{}),
		projectMergeMu: make(map[string]*sync.Mutex),
	}
	c.baseCtx, c.baseCancel = context.WithCancel(context.Background())
	maxRuns := cfg.Daemon.MaxConcurrentRuns
	if maxRuns <= 0 {
		maxRuns = defaultMaxConcurrentRuns
	}
	c.workerSlots = make(chan struct{}, maxRuns)
	c.mcp = mcpserver.New(st, c)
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
	proj, ws, err := c.git.EnsureProject(ctx, projectDir, orchAgent)
	if err != nil {
		return nil, nil, err
	}
	if err := c.store.SetLastActiveProjectID(ctx, proj.ID); err != nil {
		return nil, nil, err
	}
	return proj, ws, nil
}

// SetActiveProject validates projectID and persists it as the last-active project.
func (c *Coordinator) SetActiveProject(ctx context.Context, projectID string) (*store.Project, error) {
	proj, err := c.store.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if err := c.store.SetLastActiveProjectID(ctx, proj.ID); err != nil {
		return nil, err
	}
	return proj, nil
}

// LastActiveProjectID returns the persisted last-active project ID, or "" if none is set.
func (c *Coordinator) LastActiveProjectID(ctx context.Context) (string, error) {
	return c.store.GetLastActiveProjectID(ctx)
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
	sess, err := c.store.CreateSession(ctx, proj.ID, title, orchAgent, strings.TrimSpace(orchModel))
	if err != nil {
		return nil, nil, err
	}
	if err := c.store.SetLastActiveProjectID(ctx, proj.ID); err != nil {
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
	release, err := c.acquireSession(sessionID)
	if err != nil {
		return nil, err
	}
	defer release()
	sess, err := c.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	newModel = strings.TrimSpace(newModel)
	if sess.OrchestratorAgent == newAgent && sess.OrchestratorModel == newModel {
		return sess, nil
	}
	// When falling back to the CLI's own default, start a fresh native session
	// so a resumed thread cannot retain the cleared model override.
	keepResume := sess.OrchestratorAgent == newAgent && (newModel != "" || c.cfg.Agents[newAgent].DefaultModel != "")
	if err := c.store.UpdateSessionOrchestrator(ctx, sessionID, newAgent, newModel, keepResume); err != nil {
		return nil, err
	}
	sess, err = c.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	_ = c.store.SetLastActiveProjectID(ctx, sess.ProjectID)
	c.bus.Publish("session.orchestrator_switched", sess.ID, sess)
	return sess, nil
}

func (c *Coordinator) acquireSession(sessionID string) (func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, busy := c.activeSessions[sessionID]; busy {
		return nil, ErrSessionBusy
	}
	c.activeSessions[sessionID] = struct{}{}
	return func() {
		c.mu.Lock()
		delete(c.activeSessions, sessionID)
		c.mu.Unlock()
	}, nil
}

// SendPrompt executes one orchestrator turn for a session using its active orchestrator adapter.
// The turn is owned by the daemon, not the caller: once the session is
// acquired, cancelling ctx does not stop it. Use CancelRun or Shutdown instead.
func (c *Coordinator) SendPrompt(_ context.Context, sessionID, prompt string) (*store.Run, error) {
	release, err := c.acquireSession(sessionID)
	if err != nil {
		return nil, err
	}
	defer release()
	// Bookkeeping must still be written after Shutdown cancels baseCtx, so only
	// the run itself derives its cancellation from baseCtx (via runContext).
	ctx := context.WithoutCancel(c.baseCtx)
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

	if err := c.store.UpdateSessionState(ctx, sess.ID, store.SessionRunning, ""); err != nil {
		return nil, err
	}
	model := sess.OrchestratorModel
	if model == "" {
		model = c.cfg.Agents[sess.OrchestratorAgent].DefaultModel
	}

	run, err := c.store.CreateRun(ctx, &store.Run{
		SessionID:   sess.ID,
		WorkspaceID: mainWS.ID,
		AgentID:     ad.ID(),
		Model:       model,
		Role:        store.RoleOrchestrator,
		SafetyTier:  config.SafetyReadOnly,
		Status:      store.RunRunning,
		Prompt:      prompt,
	})
	if err != nil {
		_ = c.store.UpdateSessionState(ctx, sess.ID, store.SessionError, "")
		return nil, err
	}

	systemAppend := c.buildOrchestratorSystemBrief(ctx, sess)
	runCtx, cleanup := c.runContext(c.baseCtx, run.ID)
	defer cleanup()
	result, runErr := c.executeRun(runCtx, ad, run, mainWS, sess.OrchestratorExtID, systemAppend)
	extID, output := adapterOutput(result)
	runErr = c.finishRun(run, mainWS, extID, output, runErr)

	if runErr != nil {
		_ = c.store.UpdateSessionState(ctx, sess.ID, store.SessionError, "")
		if updated, err := c.store.GetRun(context.Background(), run.ID); err == nil {
			return updated, runErr
		}
		return run, runErr
	}
	if err := c.store.UpdateSessionState(ctx, sess.ID, store.SessionIdle, extID); err != nil {
		return run, err
	}
	return c.store.GetRun(ctx, run.ID)
}

func (c *Coordinator) buildOrchestratorSystemBrief(ctx context.Context, sess *store.Session) string {
	var b strings.Builder
	b.WriteString("You are the primary orchestrator running inside Reeve.\n")
	b.WriteString("You decide what work is needed and who should do it. Respect the user's constraints and requested assignments. Handle simple questions directly. For substantial work, break the request into bounded tasks, choose suitable workers or model endpoints, and call the delegation tools in this turn. Stop at a plan only when the user requests planning or execution is blocked. Run independent tasks in parallel when useful and respect dependencies.\n")
	b.WriteString("Use fleet_recommend_agent with each substantial CLI subtask's prompt for ranked recommendations. Check fleet_list_agents for current installed CLI workers, configured model aliases and quota availability. Consider capabilities, task fit and user constraints before selecting a candidate. If a recommended option is unavailable or blocked, choose a suitable available alternative. If none is available, explain the limitation.\n")
	b.WriteString("Use fleet_delegate for repo inspection and implementation. Your CLI run is read-only. Pass the chosen agent and model when specified with a prompt containing the scope, inputs, constraints, acceptance criteria and evidence to return. Assign edits and tests to a worker in its own worktree, or use fleet_handoff to continue in that worktree.\n")
	b.WriteString("Use model_list to discover configured endpoints and model_complete for bounded tasks such as summarisation, analysis, or a second opinion. Give the chosen model explicit instructions and expected output. Endpoints receive the prompt and any attached files. Send only relevant context and exclude credentials and secrets.\n")
	b.WriteString("Collect delegated output before synthesising your answer. For asynchronous work, use fleet_wait to block on several runs, or fleet_task_status to poll one. Inspect changes with workspace_diff and verify results against the acceptance criteria. Request follow-up work when needed and report any remaining limitations. Use memory tools for durable project decisions.\n")
	if c.cfg.Daemon.MergeApprovalRequired() {
		b.WriteString("Use workspace_merge when the user requests integration; it queues the merge for the user's approval and does not merge by itself.\n")
	} else {
		b.WriteString("Use workspace_merge when the user requests integration; it merges into the base branch immediately. If the tool is not available to you, tell the user so they can merge the worktree themselves.\n")
	}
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

func (c *Coordinator) buildWorkerSystemBrief(ctx context.Context, projectID string, budget int) string {
	brief, _ := c.store.ProjectBrief(ctx, projectID, budget)
	instructions := "Use model_list and model_complete when a configured endpoint can help with a bounded subtask. Send only relevant context and exclude credentials and secrets. Review the output before using it."
	return strings.TrimSpace(instructions + "\n\n" + brief)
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
		status := a.Health(ctx)
		settings := c.cfg.Agents[a.ID()]
		status.DefaultModel = settings.DefaultModel
		status.ModelChoices = settings.ModelChoices
		health = append(health, status)
	}
	var quotas any
	if c.quota != nil {
		q, err := c.quota.Summary(ctx)
		if err != nil {
			slog.Warn("list agents quota summary", "err", err)
		} else {
			quotas = q
		}
	}
	return map[string]any{
		"agents": health,
		"models": c.ListModels(),
		"quotas": quotas,
	}, nil
}

func (c *Coordinator) ListModels() []models.ModelInfo {
	if c.models == nil {
		return []models.ModelInfo{}
	}
	return c.models.ListModels()
}

func (c *Coordinator) CompleteModel(ctx context.Context, scope mcpserver.RunScope, req models.CompleteRequest) (*models.CompleteResponse, error) {
	if c.models == nil {
		return nil, fmt.Errorf("model client not configured")
	}
	model, ok := c.cfg.Models[req.ModelAlias]
	if !ok {
		return nil, fmt.Errorf("unknown model alias %q", req.ModelAlias)
	}
	ws, err := c.store.GetWorkspace(ctx, scope.WorkspaceID)
	if err != nil {
		return nil, err
	}
	run, err := c.store.CreateRun(ctx, &store.Run{
		SessionID:   scope.SessionID,
		WorkspaceID: ws.ID,
		ParentRunID: scope.RunID,
		AgentID:     "model:" + req.ModelAlias,
		Model:       model.Model,
		Role:        store.RoleModelCall,
		SafetyTier:  config.SafetyReadOnly,
		Status:      store.RunRunning,
		Prompt:      req.Prompt,
	})
	if err != nil {
		return nil, err
	}
	runCtx, cleanup := c.runContext(ctx, run.ID)
	defer cleanup()
	c.publishRunStatus(run, ws, store.RunRunning)

	req.ProjectID = ws.ProjectID
	req.RunID = run.ID
	req.WorkspacePath = ws.Path
	res, err := c.models.Complete(runCtx, req)
	if err != nil {
		return nil, c.finishRun(run, ws, "", "", err)
	}
	if res.Content != "" {
		c.bus.PublishRunEvent(context.Background(), run.SessionID, run.ID, "text", adapter.StreamEvent{Kind: "text", Text: res.Content})
	}
	if model.Pool != "" {
		c.bus.Publish("quota.updated", run.SessionID, map[string]any{"pool_id": model.Pool})
	}
	if err := c.finishRun(run, ws, "", res.Content, nil); err != nil {
		return nil, err
	}
	return res, nil
}

func (c *Coordinator) checkFullSafety(agentID, tier string) error {
	if tier == config.SafetyFull && c.cfg.Agents[agentID].DefaultSafety != config.SafetyFull {
		return fmt.Errorf("agent %q must be configured with default_safety=full to use safety_tier=full", agentID)
	}
	return nil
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
	switch safety {
	case config.SafetyReadOnly, config.SafetyWorktreeAuto, config.SafetyFull:
	default:
		return nil, fmt.Errorf("invalid safety_tier %q", safety)
	}
	if mode == "read_only" && safety != config.SafetyReadOnly {
		return nil, fmt.Errorf("workspace_mode=read_only requires safety_tier=read_only")
	}
	if err := c.checkFullSafety(ad.ID(), safety); err != nil {
		return nil, err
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
	if needWriteLock && ws.IsMain {
		return nil, fmt.Errorf("writable delegation requires a separate worktree")
	}

	run, err := c.store.CreateRun(ctx, &store.Run{
		SessionID:   scope.SessionID,
		WorkspaceID: ws.ID,
		ParentRunID: scope.RunID,
		AgentID:     ad.ID(),
		Model:       cmp.Or(req.Model, c.cfg.Agents[ad.ID()].DefaultModel),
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
			return nil, c.finishRun(run, ws, "", "", err)
		}
	}

	brief := c.buildWorkerSystemBrief(ctx, proj.ID, 3072)
	return c.runWorker(ctx, ad, run, ws, "", brief, req.Async)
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
	if ws.IsMain {
		return nil, fmt.Errorf("a worker handoff requires a separate worktree")
	}
	if ws.LockRunID != "" {
		return nil, fmt.Errorf("cannot hand off %q: %w (held by %s)", ws.Name, store.ErrWorkspaceLock, ws.LockRunID)
	}

	run, err := c.store.CreateRun(ctx, &store.Run{
		SessionID:   scope.SessionID,
		WorkspaceID: ws.ID,
		ParentRunID: scope.RunID,
		AgentID:     ad.ID(),
		Model:       cmp.Or(req.Model, c.cfg.Agents[ad.ID()].DefaultModel),
		Role:        store.RoleWorker,
		SafetyTier:  config.SafetyWorktreeAuto,
		Status:      store.RunRunning,
		Prompt:      req.Instruction,
	})
	if err != nil {
		return nil, err
	}
	if err := c.store.AcquireWorkspaceLock(ctx, ws.ID, run.ID); err != nil {
		return nil, c.finishRun(run, ws, "", "", err)
	}
	releaseLockOnErr := true
	defer func() {
		if releaseLockOnErr {
			_ = c.store.ReleaseWorkspaceLock(context.Background(), ws.ID, run.ID)
		}
	}()

	createCP := true
	if req.CreateCheckpoint != nil {
		createCP = *req.CreateCheckpoint
	}
	var cp *store.Checkpoint
	if createCP {
		cp, err = c.git.Checkpoint(ctx, ws, scope.RunID, fmt.Sprintf("pre-handoff to %s", ad.ID()))
		if err != nil {
			return nil, c.finishRun(run, ws, "", "", fmt.Errorf("pre-handoff checkpoint: %w", err))
		}
	}

	packet, err := c.git.HandoffPacket(ctx, ws, req.Instruction)
	if err != nil {
		return nil, c.finishRun(run, ws, "", "", err)
	}
	brief := c.buildWorkerSystemBrief(ctx, scope.ProjectID, 2048)
	systemAppend := strings.TrimSpace(brief + "\n\n" + packet)

	c.bus.PublishRunEvent(ctx, scope.SessionID, run.ID, "handoff", map[string]any{
		"workspace":     ws.Name,
		"to_agent":      ad.ID(),
		"checkpoint_id": checkpointID(cp),
	})

	releaseLockOnErr = false
	out, err := c.runWorker(ctx, ad, run, ws, "", systemAppend, req.Async)
	if err != nil {
		return nil, err
	}
	out["checkpoint_id"] = checkpointID(cp)
	return out, nil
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

// WaitRuns waits until every listed run has finished, the timeout passes, or
// ctx ends. Duplicate IDs are collapsed, keeping first-seen order.
func (c *Coordinator) WaitRuns(ctx context.Context, runIDs []string, timeout time.Duration) (any, error) {
	seen := make(map[string]bool, len(runIDs))
	var ids []string
	for _, id := range runIDs {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	subID, evCh := c.bus.Subscribe(64)
	defer c.bus.Unsubscribe(subID)

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	// Fallback poll handles runs that finish if the subscriber buffer overflows.
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		entries := make([]map[string]any, 0, len(ids))
		done := true
		for _, id := range ids {
			run, err := c.store.GetRun(ctx, id)
			if err != nil {
				return nil, err
			}
			switch run.Status {
			case store.RunCompleted, store.RunFailed, store.RunCancelled:
			default:
				done = false
			}
			entries = append(entries, map[string]any{
				"run_id": run.ID,
				"status": run.Status,
				"output": run.FinalOutput,
				"error":  run.ErrorText,
			})
		}
		if done {
			return map[string]any{"timed_out": false, "runs": entries}, nil
		}
	waitLoop:
		for {
			select {
			case env, ok := <-evCh:
				if !ok {
					break waitLoop
				}
				if env.Type == "run.status" && seen[env.RunID] {
					break waitLoop
				}
			case <-tick.C:
				break waitLoop
			case <-deadline.C:
				return map[string]any{"timed_out": true, "runs": entries}, nil
			case <-ctx.Done():
				return map[string]any{"timed_out": true, "runs": entries}, nil
			}
		}
	}
}

func (c *Coordinator) MessageWorker(ctx context.Context, scope mcpserver.RunScope, runID, message string) (any, error) {
	prev, err := c.store.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if prev.Status == store.RunRunning || prev.Status == store.RunQueued {
		return nil, fmt.Errorf("worker run %q is still %s", runID, prev.Status)
	}
	ad, err := c.getAdapter(prev.AgentID)
	if err != nil {
		return nil, err
	}
	if err := c.checkFullSafety(ad.ID(), prev.SafetyTier); err != nil {
		return nil, err
	}
	ws, err := c.store.GetWorkspace(ctx, prev.WorkspaceID)
	if err != nil {
		return nil, err
	}
	needLock := prev.SafetyTier != config.SafetyReadOnly
	if needLock && ws.IsMain {
		return nil, fmt.Errorf("a writable worker follow-up requires a separate worktree")
	}
	run, err := c.store.CreateRun(ctx, &store.Run{
		SessionID:   prev.SessionID,
		WorkspaceID: ws.ID,
		ParentRunID: scope.RunID,
		AgentID:     prev.AgentID,
		Model:       cmp.Or(prev.Model, c.cfg.Agents[ad.ID()].DefaultModel),
		Role:        store.RoleWorker,
		SafetyTier:  prev.SafetyTier,
		Status:      store.RunRunning,
		Prompt:      message,
	})
	if err != nil {
		return nil, err
	}
	if needLock {
		if err := c.store.AcquireWorkspaceLock(ctx, ws.ID, run.ID); err != nil {
			return nil, c.finishRun(run, ws, "", "", err)
		}
	}
	brief := c.buildWorkerSystemBrief(ctx, ws.ProjectID, 2048)
	return c.runWorker(ctx, ad, run, ws, prev.ExternalID, brief, false)
}

// runWorker owns the worker context and any write lock through checkpoint and teardown.
func (c *Coordinator) runWorker(ctx context.Context, ad adapter.AgentAdapter, run *store.Run, ws *store.Workspace, resumeExtID, brief string, async bool) (map[string]any, error) {
	if async {
		ctx = c.baseCtx
	}
	runCtx, cleanup := c.runContext(ctx, run.ID)
	execute := func() error {
		defer cleanup()
		// Release the write lock before the run is published as finished, so
		// whoever reacts to that status finds the workspace free. The deferred
		// call only covers a panic or early exit; releasing twice is harmless.
		release := func() {
			if run.SafetyTier == config.SafetyReadOnly {
				return
			}
			if rerr := c.store.ReleaseWorkspaceLock(context.Background(), ws.ID, run.ID); rerr != nil {
				slog.Error("release worker workspace lock", "workspace", ws.ID, "run", run.ID, "err", rerr)
			}
		}
		defer release()
		result, err := c.executeRun(runCtx, ad, run, ws, resumeExtID, brief)
		if run.SafetyTier != config.SafetyReadOnly && !ws.IsMain {
			_, checkpointErr := c.git.Checkpoint(context.Background(), ws, run.ID, fmt.Sprintf("%s finished delegated task", ad.ID()))
			err = errors.Join(err, checkpointErr)
		}
		release()
		extID, out := adapterOutput(result)
		return c.finishRun(run, ws, extID, out, err)
	}
	out := map[string]any{"run_id": run.ID, "workspace_name": ws.Name, "status": store.RunRunning}
	if async {
		go func() { _ = execute() }()
		return out, nil
	}
	runErr := execute()
	updated, err := c.store.GetRun(context.Background(), run.ID)
	if err != nil {
		return nil, errors.Join(runErr, err)
	}
	out["status"] = updated.Status
	out["output"] = updated.FinalOutput
	if runErr != nil {
		out["error"] = runErr.Error()
	}
	return out, nil
}

// CancelRun stops a run. For a live run it waits until the agent subprocess has
// exited before releasing the workspace lock, so no second writer can start in
// the same worktree while the old process is still alive.
func (c *Coordinator) CancelRun(ctx context.Context, runID string) error {
	c.mu.RLock()
	cancel, ok := c.cancels[runID]
	c.mu.RUnlock()
	if ok {
		cancel()
		return nil
	}
	run, err := c.store.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.Status == store.RunRunning || run.Status == store.RunQueued {
		return fmt.Errorf("run %q is not active", runID)
	}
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

// CompareCheckpoints compares two checkpoints, or a checkpoint and the live workspace.
func (c *Coordinator) CompareCheckpoints(ctx context.Context, ws *store.Workspace, from, to string) (string, string, error) {
	return c.git.CompareCheckpoints(ctx, ws, from, to)
}

// CreateManualCheckpoint takes the workspace writer lock while saving a snapshot.
func (c *Coordinator) CreateManualCheckpoint(ctx context.Context, ws *store.Workspace, summary string) (*store.Checkpoint, error) {
	lockID := "manual_" + uuid.NewString()
	if err := c.store.AcquireWorkspaceLock(ctx, ws.ID, lockID); err != nil {
		return nil, err
	}
	defer func() {
		if err := c.store.ReleaseWorkspaceLock(context.Background(), ws.ID, lockID); err != nil {
			slog.Error("release manual checkpoint lock", "workspace", ws.ID, "err", err)
		}
	}()
	return c.git.Checkpoint(ctx, ws, "", summary)
}

func (c *Coordinator) mergeMutex(projectID string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	mu, ok := c.projectMergeMu[projectID]
	if !ok {
		mu = &sync.Mutex{}
		c.projectMergeMu[projectID] = mu
	}
	return mu
}

// mergeApprovalRequired enforces require_merge_approval across multi-project
// daemons: if global config or the project's own .reeve/config.toml sets it to
// true, approval is required.
func (c *Coordinator) mergeApprovalRequired(projectRoot string) bool {
	if c.cfg.Daemon.MergeApprovalRequired() {
		return true
	}
	if req, ok := config.ProjectMergeApproval(projectRoot); ok && req {
		return true
	}
	return false
}

func (c *Coordinator) acquireOpLock(ctx context.Context, wsID, prefix string) (func(), error) {
	lockID := prefix + "_" + uuid.NewString()
	if err := c.store.AcquireWorkspaceLock(ctx, wsID, lockID); err != nil {
		return nil, err
	}
	return func() {
		if err := c.store.ReleaseWorkspaceLock(context.Background(), wsID, lockID); err != nil {
			slog.Error("release workspace operation lock", "workspace", wsID, "op", prefix, "err", err)
		}
	}, nil
}

func (c *Coordinator) CheckpointWorkspace(ctx context.Context, projectID, workspaceName, runID, summary string) (*store.Checkpoint, error) {
	ws, err := c.store.GetWorkspaceByName(ctx, projectID, workspaceName)
	if err != nil {
		return nil, err
	}
	unlock, err := c.acquireOpLock(ctx, ws.ID, "checkpoint")
	if err != nil {
		return nil, err
	}
	defer unlock()
	return c.git.Checkpoint(ctx, ws, runID, summary)
}

func (c *Coordinator) RollbackWorkspace(ctx context.Context, projectID, workspaceName, checkpointID string) error {
	ws, err := c.store.GetWorkspaceByName(ctx, projectID, workspaceName)
	if err != nil {
		return err
	}
	unlock, err := c.acquireOpLock(ctx, ws.ID, "rollback")
	if err != nil {
		return err
	}
	defer unlock()
	unlocked := *ws
	unlocked.LockRunID = ""
	return c.git.Rollback(ctx, &unlocked, checkpointID)
}

func (c *Coordinator) MergeWorkspace(ctx context.Context, projectID, workspaceName, runID, strategy string) (any, error) {
	strategy, err := gitwt.ValidateMergeStrategy(strategy)
	if err != nil {
		return nil, err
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

	if c.mergeApprovalRequired(proj.RootPath) {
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

	pmu := c.mergeMutex(proj.ID)
	pmu.Lock()
	defer pmu.Unlock()
	unlock, err := c.acquireOpLock(ctx, ws.ID, "merge")
	if err != nil {
		return nil, err
	}
	defer unlock()
	unlocked := *ws
	unlocked.LockRunID = ""
	sha, err := c.git.Merge(ctx, proj, &unlocked, strategy)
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
	pm, err := c.store.ClaimPendingMerge(ctx, mergeID)
	if err != nil {
		return "", err
	}
	revert := func() {
		if rerr := c.store.FinishClaimedMerge(context.Background(), pm.ID, store.MergeStatusPending); rerr != nil {
			slog.Error("revert claimed merge to pending", "merge_id", pm.ID, "err", rerr)
		}
	}
	proj, err := c.store.GetProject(ctx, pm.ProjectID)
	if err != nil {
		revert()
		return "", err
	}
	ws, err := c.store.GetWorkspace(ctx, pm.WorkspaceID)
	if err != nil {
		revert()
		return "", err
	}
	pmu := c.mergeMutex(proj.ID)
	pmu.Lock()
	defer pmu.Unlock()
	unlock, err := c.acquireOpLock(ctx, ws.ID, "merge")
	if err != nil {
		revert()
		return "", err
	}
	defer unlock()
	unlocked := *ws
	unlocked.LockRunID = ""
	sha, err := c.git.Merge(ctx, proj, &unlocked, pm.Strategy)
	if err != nil {
		revert()
		return "", err
	}
	if err := c.store.FinishClaimedMerge(context.Background(), pm.ID, store.MergeStatusApproved); err != nil {
		// The git merge has already landed, so report it; start-up recovery
		// returns the row to pending if it is still claimed.
		slog.Error("record approved merge", "merge_id", pm.ID, "commit_sha", sha, "err", err)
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

// runContext gives a run its cancellable context, derived from ctx and also
// cancelled when baseCtx is. It registers the cancel func for CancelRun and
// counts the run for Shutdown. A run created after Shutdown has begun gets an
// already-cancelled context and is not counted, so runs.Add never races
// runs.Wait.
func (c *Coordinator) runContext(ctx context.Context, runID string) (context.Context, func()) {
	runCtx, cancel := context.WithCancel(ctx)
	stopBase := context.AfterFunc(c.baseCtx, cancel)
	c.mu.Lock()
	c.cancels[runID] = cancel
	tracked := !c.shuttingDown
	if tracked {
		c.runs.Add(1)
	}
	c.mu.Unlock()
	if !tracked {
		// AfterFunc fires asynchronously; cancel now so the run cannot start.
		cancel()
	}
	return runCtx, func() {
		stopBase()
		cancel()
		c.mu.Lock()
		delete(c.cancels, runID)
		c.mu.Unlock()
		if tracked {
			c.runs.Done()
		}
	}
}

// executeRun registers a scoped MCP token, invokes the adapter, and persists usage and events.
func (c *Coordinator) executeRun(
	ctx context.Context,
	ad adapter.AgentAdapter,
	run *store.Run,
	ws *store.Workspace,
	resumeExtID string,
	systemAppend string,
) (*adapter.RunResult, error) {
	c.mu.RLock()
	mcpBase := c.mcpBaseURL
	c.mu.RUnlock()
	c.publishRunStatus(run, ws, store.RunRunning)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if run.Role == store.RoleWorker {
		release, err := c.acquireWorkerSlot(ctx, run, ws)
		if err != nil {
			return nil, err
		}
		defer release()
	}

	tok := c.mcp.RegisterRun(mcpserver.RunScope{
		ProjectID:   ws.ProjectID,
		SessionID:   run.SessionID,
		RunID:       run.ID,
		WorkspaceID: ws.ID,
		AgentID:     ad.ID(),
		Role:        run.Role,
	})
	defer c.mcp.UnregisterRun(tok)

	// Record the subprocess identity so a restarted daemon can find it. Use a
	// context that outlives cancellation so the record lands even mid-cancel.
	defer func() { _ = c.store.DeleteRunProcess(context.Background(), run.ID) }()
	onProcessStart := func(pid int) {
		bg := context.Background()
		psCtx, psCancel := context.WithTimeout(bg, 2*time.Second)
		started, err := adapter.ProcessStartTime(psCtx, pid)
		psCancel()
		if err != nil {
			slog.Warn("read agent process start time", "run", run.ID, "pid", pid, "err", err)
			return
		}
		if err := c.store.RecordRunProcess(bg, run.ID, pid, started); err != nil {
			slog.Warn("record agent process", "run", run.ID, "pid", pid, "err", err)
		}
	}

	start := time.Now()
	res, err := ad.Run(ctx, adapter.RunRequest{
		OnProcessStart:     onProcessStart,
		RunID:              run.ID,
		Role:               run.Role,
		Prompt:             run.Prompt,
		WorkDir:            ws.Path,
		Model:              run.Model,
		SafetyTier:         run.SafetyTier,
		ResumeExternalID:   resumeExtID,
		MCPURL:             mcpBase + "/" + tok,
		MCPToken:           tok,
		SystemAppend:       systemAppend,
		EnsureExclude:      c.git.EnsurePrivateExclude,
		MergeNeedsApproval: c.cfg.Daemon.MergeApprovalRequired(),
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

	if err == nil {
		err = ctx.Err()
	}
	return res, err
}

func adapterOutput(res *adapter.RunResult) (externalID, output string) {
	if res == nil {
		return "", ""
	}
	return res.ExternalID, res.FinalOutput
}

func (c *Coordinator) publishRunStatus(run *store.Run, ws *store.Workspace, status string) {
	c.bus.PublishRunEvent(context.Background(), run.SessionID, run.ID, "status", map[string]any{
		"status":        status,
		"agent":         run.AgentID,
		"model":         run.Model,
		"workspace":     ws.Name,
		"role":          run.Role,
		"parent_run_id": run.ParentRunID,
	})
}

func (c *Coordinator) finishRun(run *store.Run, ws *store.Workspace, externalID, output string, runErr error) error {
	ctx := context.Background()
	status, message := store.RunCompleted, ""
	if runErr != nil {
		status = store.RunFailed
		if errors.Is(runErr, context.Canceled) {
			status = store.RunCancelled
		}
		message = runErr.Error()
	}
	if err := c.store.UpdateRunStatus(ctx, run.ID, status, externalID, output, message, true); err != nil {
		return errors.Join(runErr, err)
	}
	if runErr != nil {
		c.bus.PublishRunEvent(ctx, run.SessionID, run.ID, "error", map[string]any{"error": message})
	}
	c.publishRunStatus(run, ws, status)
	c.bus.EndRun(run.ID)
	return runErr
}

// acquireWorkerSlot blocks until a worker slot is free (daemon.max_concurrent_runs)
// or ctx is cancelled. The returned function releases the slot.
func (c *Coordinator) acquireWorkerSlot(ctx context.Context, run *store.Run, ws *store.Workspace) (func(), error) {
	select {
	case c.workerSlots <- struct{}{}:
	default:
		c.publishRunStatus(run, ws, store.RunQueued)
		select {
		case c.workerSlots <- struct{}{}:
			c.publishRunStatus(run, ws, store.RunRunning)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return func() { <-c.workerSlots }, nil
}

func checkpointID(cp *store.Checkpoint) string {
	if cp == nil {
		return ""
	}
	return cp.ID
}
