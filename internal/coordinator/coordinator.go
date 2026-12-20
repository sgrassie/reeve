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
	"github.com/stuart/reeve/internal/github"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/notify"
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
	notifier       notify.Notifier
	github         github.Client
	mcpBaseURL     string
	cancels        map[string]context.CancelFunc
	activeSessions map[string]struct{}
	// attachedSessions maps an attach lease ID to its session's release.
	attachedSessions map[string]attachedSession
	projectMergeMu   map[string]*sync.Mutex

	// baseCtx is the parent of every run's cancellation; Shutdown cancels it.
	// runs counts live run contexts. shuttingDown (guarded by mu) stops new
	// runs from joining runs once Shutdown has started waiting on it.
	baseCtx      context.Context
	baseCancel   context.CancelFunc
	runs         sync.WaitGroup
	shuttingDown bool

	// Live model discovery is cached per agent and refreshed in the
	// background. discoveries tracks those refresh goroutines.
	modelDiscoveryMu      sync.Mutex
	modelDiscovery        map[string]*modelDiscoveryCache
	modelDiscoveryClosed  bool
	modelDiscoveryTTL     time.Duration
	modelDiscoveryTimeout time.Duration
	discoveries           sync.WaitGroup

	// workerSlots caps concurrently executing worker runs. Orchestrator runs are
	// not capped: they may block on synchronous delegations, so capping them
	// could deadlock.
	workerSlots chan struct{}
	// localSlots caps worker runs per model alias that declares a worker
	// (models.<alias>.max_parallel). A run takes its local permit before a
	// worker slot, so runs queued for a busy local server hold no slot that
	// a paid worker could use. Model calls never take a permit: the server
	// queues them itself, and a local worker calling model_complete would
	// otherwise wait on its own permit.
	localSlots map[string]chan struct{}
	// mapDeadline bounds one model_map call, so it returns before the
	// calling CLI gives up on the tool call.
	mapDeadline time.Duration
}

const (
	defaultRetentionDays     = 30
	minRetentionDays         = 8
	defaultMaxConcurrentRuns = 4
	defaultMapDeadline       = 240 * time.Second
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
		cfg:              cfg,
		store:            st,
		git:              gitMgr,
		bus:              bus,
		quota:            qe,
		prober:           quota.NewProber(cfg, qe, modelClient),
		models:           modelClient,
		adapters:         adapters,
		mcpBaseURL:       "http://" + cfg.Daemon.Listen + "/mcp",
		cancels:          make(map[string]context.CancelFunc),
		activeSessions:   make(map[string]struct{}),
		attachedSessions: make(map[string]attachedSession),
		projectMergeMu:   make(map[string]*sync.Mutex),
		modelDiscovery:   make(map[string]*modelDiscoveryCache),
		// Overridable in tests.
		modelDiscoveryTTL:     defaultModelDiscoveryTTL,
		modelDiscoveryTimeout: defaultModelDiscoveryTimeout,
	}
	c.baseCtx, c.baseCancel = context.WithCancel(context.Background())
	if st != nil && bus != nil {
		st.SetMemoryObserver(func(projectID string) {
			bus.Publish("memory.updated", "", map[string]string{"project_id": projectID})
		})
	}
	maxRuns := cfg.Daemon.MaxConcurrentRuns
	if maxRuns <= 0 {
		maxRuns = defaultMaxConcurrentRuns
	}
	c.workerSlots = make(chan struct{}, maxRuns)
	c.mapDeadline = defaultMapDeadline
	c.localSlots = make(map[string]chan struct{})
	for alias, mc := range cfg.Models {
		if n := mc.Parallel(); mc.WorkerAgent != "" && n > 0 {
			c.localSlots[alias] = make(chan struct{}, n)
		}
	}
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

// ResolveSession marks a session as needing nothing more, or reopens it. A
// new prompt reopens a resolved session by itself.
func (c *Coordinator) ResolveSession(ctx context.Context, sessionID string, resolved bool) (*store.Session, error) {
	if err := c.store.SetSessionResolved(ctx, sessionID, resolved); err != nil {
		return nil, err
	}
	sess, err := c.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	c.bus.Publish("session.resolved", sess.ID, sess)
	return sess, nil
}

// SendPrompt executes one orchestrator turn for a session using its active orchestrator adapter.
// The turn is owned by the daemon, not the caller: once the session is
// acquired, cancelling ctx does not stop it. Use CancelRun or Shutdown instead.
func (c *Coordinator) SendPrompt(_ context.Context, sessionID, prompt string) (*store.Run, error) {
	_, execute, err := c.preparePrompt(sessionID, prompt)
	if err != nil {
		return nil, err
	}
	return execute()
}

// StartPrompt records an orchestrator turn and runs it in the background,
// returning the running run at once. Follow it with GetRun, the run's events
// or the SSE stream. Shutdown cancels and waits for it like any other run.
func (c *Coordinator) StartPrompt(_ context.Context, sessionID, prompt string) (*store.Run, error) {
	run, execute, err := c.preparePrompt(sessionID, prompt)
	if err != nil {
		return nil, err
	}
	started := *run
	go func() { _, _ = execute() }()
	return &started, nil
}

// preparePrompt acquires the session and records its orchestrator run. The
// returned function executes the turn and releases the session; it must be
// called exactly once.
func (c *Coordinator) preparePrompt(sessionID, prompt string) (*store.Run, func() (*store.Run, error), error) {
	// A paused project refuses the prompt even while its last cancelled turn
	// is still winding down, so the caller learns why rather than "busy".
	if sess, err := c.store.GetSession(context.WithoutCancel(c.baseCtx), sessionID); err == nil {
		if err := c.checkNotPaused(context.WithoutCancel(c.baseCtx), sess.ProjectID); err != nil {
			return nil, nil, err
		}
	}
	release, err := c.acquireSession(sessionID)
	if err != nil {
		return nil, nil, err
	}
	ok := false
	defer func() {
		if !ok {
			release()
		}
	}()
	// Bookkeeping must still be written after Shutdown cancels baseCtx, so only
	// the run itself derives its cancellation from baseCtx (via runContext).
	ctx := context.WithoutCancel(c.baseCtx)
	sess, err := c.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}
	if err := c.checkNotPaused(ctx, sess.ProjectID); err != nil {
		return nil, nil, err
	}
	ad, err := c.getAdapter(sess.OrchestratorAgent)
	if err != nil {
		return nil, nil, err
	}
	mainWS, err := c.store.GetWorkspaceByName(ctx, sess.ProjectID, "main")
	if err != nil {
		return nil, nil, fmt.Errorf("lookup main workspace: %w", err)
	}

	if err := c.store.UpdateSessionState(ctx, sess.ID, store.SessionRunning, ""); err != nil {
		return nil, nil, err
	}
	if sess.Resolved {
		if err := c.store.SetSessionResolved(ctx, sess.ID, false); err != nil {
			return nil, nil, err
		}
	}
	if sess.SnoozedUntil != nil {
		if err := c.store.SetSessionSnooze(ctx, sess.ID, nil); err != nil {
			return nil, nil, err
		}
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
		return nil, nil, err
	}

	// Register the run before returning so CancelRun and Shutdown see it even
	// when it executes in the background.
	runCtx, cleanup := c.runContext(c.baseCtx, run.ID)
	ok = true
	execute := func() (*store.Run, error) {
		// Runs after release: answers given during the turn start the next one.
		defer func() { go c.deliverAnswers(sess.ID) }()
		defer release()
		defer cleanup()
		var systemAppend string
		var reportIDs []string
		if sess.Kind == store.SessionKindProject {
			systemAppend, reportIDs = c.buildProjectCoordinatorBrief(ctx, sess)
		} else {
			systemAppend = c.buildOrchestratorSystemBrief(ctx, sess)
		}
		result, runErr := c.executeRun(runCtx, ad, run, mainWS, sess.OrchestratorExtID, systemAppend)
		extID, output := adapterOutput(result)
		runErr = c.finishRun(run, mainWS, extID, output, runErr)

		if runErr != nil {
			c.report(ctx, sess, store.ReportTurnFailed, run.ID, "Asked: "+clip(prompt, 200)+"\nError: "+runErr.Error())
			_ = c.store.UpdateSessionState(ctx, sess.ID, store.SessionError, "")
			if updated, err := c.store.GetRun(context.Background(), run.ID); err == nil {
				return updated, runErr
			}
			return run, runErr
		}
		if len(reportIDs) > 0 {
			if err := c.store.MarkReportsDelivered(ctx, reportIDs); err != nil {
				slog.Warn("mark reports delivered", "session", sess.ID, "err", err)
			}
		}
		c.autoWatchPRs(ctx, sess, output)
		c.report(ctx, sess, store.ReportTurnFinished, run.ID, "Asked: "+clip(prompt, 200)+"\nAnswered: "+clip(output, 400))
		if err := c.store.UpdateSessionState(ctx, sess.ID, store.SessionIdle, extID); err != nil {
			return run, err
		}
		return c.store.GetRun(ctx, run.ID)
	}
	return run, execute, nil
}

// --- mcpserver.ControlPlane implementation ---

// Fleet is the agents, local models and quota pools the daemon knows about.
type Fleet struct {
	Agents []adapter.HealthStatus `json:"agents"`
	Models []models.ModelInfo     `json:"models"`
	Quotas []quota.PoolStatus     `json:"quotas"`
}

// Fleet reports adapter health, declared models and quota pools. A quota
// summary failure is logged and leaves Quotas empty.
func (c *Coordinator) Fleet(ctx context.Context) (Fleet, error) {
	c.mu.RLock()
	adapters := make([]adapter.AgentAdapter, 0, len(c.adapters))
	for _, a := range c.adapters {
		adapters = append(adapters, a)
	}
	c.mu.RUnlock()

	fleet := Fleet{
		Agents: make([]adapter.HealthStatus, 0, len(adapters)),
		Models: c.ListModels(),
		Quotas: []quota.PoolStatus{},
	}
	for _, a := range adapters {
		status := a.Health(ctx)
		settings := c.cfg.Agents[a.ID()]
		status.DefaultModel = settings.DefaultModel
		var discovered []string
		if status.Installed && !settings.DisableModelDiscovery {
			if lister, ok := a.(adapter.ModelLister); ok {
				discovered = c.discoveredModelChoices(a.ID(), lister)
			}
		}
		status.ModelChoices = mergeModelChoices(settings.ModelChoices, discovered)
		fleet.Agents = append(fleet.Agents, status)
	}
	if c.quota != nil {
		q, err := c.quota.Summary(ctx)
		if err != nil {
			slog.Warn("list agents quota summary", "err", err)
		} else if q != nil {
			fleet.Quotas = q
		}
	}
	return fleet, nil
}

// ListAgents implements mcpserver.ControlPlane.
func (c *Coordinator) ListAgents(ctx context.Context) (any, error) {
	return c.Fleet(ctx)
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

// MapModel runs one prompt over each file in turn, as separate model calls
// under the caller's run. A file's failure is recorded in its entry. When the
// deadline passes, the files not yet done are returned as RemainingFiles so
// the caller can ask again; cancelling ctx stops the loop with an error.
func (c *Coordinator) MapModel(ctx context.Context, scope mcpserver.RunScope, in mcpserver.MapInput) (*mcpserver.MapResult, error) {
	if _, ok := c.cfg.Models[in.Model]; !ok {
		return nil, fmt.Errorf("unknown model alias %q", in.Model)
	}
	if len(in.Files) == 0 {
		return nil, fmt.Errorf("files is required")
	}
	if len(in.Files) > mcpserver.MaxMapFiles {
		return nil, fmt.Errorf("model_map accepts at most %d files per call, got %d", mcpserver.MaxMapFiles, len(in.Files))
	}
	mapCtx, cancel := context.WithTimeout(ctx, c.mapDeadline)
	defer cancel()

	out := &mcpserver.MapResult{Results: make([]mcpserver.MapFileResult, 0, len(in.Files))}
	for i, file := range in.Files {
		if mapCtx.Err() == nil {
			res, err := c.CompleteModel(mapCtx, scope, models.CompleteRequest{
				ModelAlias:   in.Model,
				System:       in.System,
				Prompt:       in.Prompt,
				ContextFiles: []string{file},
				MaxTokens:    in.MaxTokens,
				JSONMode:     in.JSONMode,
			})
			if err == nil {
				out.InputTokens += res.InputTokens
				out.OutputTokens += res.OutputTokens
				out.Results = append(out.Results, mcpserver.MapFileResult{File: file, Content: res.Content, Truncated: len(res.TruncatedFiles) > 0})
				continue
			}
			if mapCtx.Err() == nil {
				out.Results = append(out.Results, mcpserver.MapFileResult{File: file, Error: err.Error()})
				continue
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Out of time. A file that had the whole call to itself and still did
		// not finish is an error: offering it again would never succeed.
		rest := in.Files[i:]
		if i == 0 {
			out.Results = append(out.Results, mcpserver.MapFileResult{File: file,
				Error: fmt.Sprintf("timed out after %s: the file is too large or the model too slow for one call", c.mapDeadline)})
			rest = in.Files[1:]
		}
		out.RemainingFiles = append(out.RemainingFiles, rest...)
		break
	}
	return out, nil
}

func (c *Coordinator) checkFullSafety(agentID, tier string) error {
	if tier == config.SafetyFull && c.cfg.Agents[agentID].DefaultSafety != config.SafetyFull {
		return fmt.Errorf("agent %q must be configured with default_safety=full to use safety_tier=full", agentID)
	}
	return nil
}

func (c *Coordinator) Delegate(ctx context.Context, scope mcpserver.RunScope, req mcpserver.DelegateInput) (any, error) {
	if err := c.checkNotPaused(ctx, scope.ProjectID); err != nil {
		return nil, err
	}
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

	brief := c.buildWorkerSystemBrief(ctx, proj.ID, run.AgentID, run.Model, 3072)
	return c.runWorker(ctx, ad, run, ws, "", brief, req.Async)
}

// Handoff checkpoints an existing worktree and starts a different agent inside that same worktree
// with a structured Handoff Packet describing previous runs, diffs, and worktree notes.
func (c *Coordinator) Handoff(ctx context.Context, scope mcpserver.RunScope, req mcpserver.HandoffInput) (any, error) {
	if err := c.checkNotPaused(ctx, scope.ProjectID); err != nil {
		return nil, err
	}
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

	toModel := cmp.Or(req.Model, c.cfg.Agents[ad.ID()].DefaultModel)
	run, err := c.store.CreateRun(ctx, &store.Run{
		SessionID:   scope.SessionID,
		WorkspaceID: ws.ID,
		ParentRunID: scope.RunID,
		AgentID:     ad.ID(),
		Model:       toModel,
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
	brief := c.buildWorkerSystemBrief(ctx, scope.ProjectID, ad.ID(), toModel, 2048)
	systemAppend := strings.TrimSpace(brief + "\n\n" + packet)

	if _, toLocal := c.isLocalWorker(ad.ID(), toModel); !toLocal {
		c.markLocalRunsEscalated(ctx, ws.ID, run.ID)
	}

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
	brief := c.buildWorkerSystemBrief(ctx, ws.ProjectID, run.AgentID, run.Model, 2048)
	return c.runWorker(ctx, ad, run, ws, prev.ExternalID, brief, false)
}

// markLocalRunsEscalated records that the local worker's work in a worktree
// was handed to a different kind of agent, which means it fell short; routing
// learns from that. It marks the first run of the unbroken series of local
// worker runs that precedes the handoff run: the delegated task, whose prompt
// says which kind of task failed. Corrections sent to it afterwards are left
// alone, so one failed task counts once and under its own kind.
func (c *Coordinator) markLocalRunsEscalated(ctx context.Context, workspaceID, handoffRunID string) {
	runs, err := c.store.ListRunsByWorkspace(ctx, workspaceID, 50)
	if err != nil {
		slog.Warn("record escalation", "workspace", workspaceID, "err", err)
		return
	}
	var root *store.Run
	for _, prev := range runs { // newest first
		if prev.ID == handoffRunID || prev.Role != store.RoleWorker {
			continue
		}
		if _, local := c.isLocalWorker(prev.AgentID, prev.Model); !local {
			break
		}
		root = prev
	}
	if root == nil {
		return
	}
	if err := c.store.MarkRunEscalated(ctx, root.ID); err != nil {
		slog.Warn("record escalation", "run", root.ID, "err", err)
	}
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
	pool := c.runPool(ad, run.Model)
	if run.Role == store.RoleWorker {
		var gates []chan struct{}
		if alias, ok := c.isLocalWorker(ad.ID(), run.Model); ok && c.localSlots[alias] != nil {
			gates = append(gates, c.localSlots[alias])
		}
		release, err := c.acquireWorkerSlots(ctx, run, ws, append(gates, c.workerSlots)...)
		if err != nil {
			return nil, err
		}
		defer release()
	}

	projectCoordinator := c.isProjectCoordinatorRun(run)
	tok := c.mcp.RegisterRun(mcpserver.RunScope{
		ProjectID:          ws.ProjectID,
		SessionID:          run.SessionID,
		RunID:              run.ID,
		WorkspaceID:        ws.ID,
		AgentID:            ad.ID(),
		Role:               run.Role,
		ProjectCoordinator: projectCoordinator,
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
		ProjectCoordinator: projectCoordinator,
	}, func(ev adapter.StreamEvent) {
		if ev.Kind == "model" {
			c.recordReportedModel(run, ev.Model)
		}
		c.bus.PublishRunEvent(context.Background(), run.SessionID, run.ID, ev.Kind, ev)
		if ev.RateLimit != nil && pool != "" {
			_ = c.quota.RecordSnapshot(context.Background(), store.QuotaSnapshot{
				PoolID:         pool,
				WindowKind:     ev.RateLimit.WindowKind,
				UtilizationPct: ev.RateLimit.UtilizationPct,
				ResetsAt:       ev.RateLimit.ResetsAt,
				Source:         ev.RateLimit.Source,
				RawMetaJSON:    ev.RateLimit.RawMetaJSON,
			})
			c.bus.Publish("quota.updated", run.SessionID, map[string]any{"pool_id": pool})
		}
	})
	durMS := time.Since(start).Milliseconds()

	if res != nil && res.Model != "" && run.Model == "" {
		// For adapters that report the model only with their result.
		c.recordReportedModel(run, res.Model)
		if run.Model == res.Model {
			c.bus.PublishRunEvent(context.Background(), run.SessionID, run.ID, "model", adapter.StreamEvent{Kind: "model", Model: res.Model})
		}
	}
	if res != nil {
		if pool != "" && (res.Usage.InputTokens > 0 || res.Usage.OutputTokens > 0 || res.Usage.ThinkingTokens > 0) {
			_ = c.quota.RecordUsage(context.Background(), store.UsageEvent{
				PoolID:           pool,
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
			c.bus.Publish("quota.updated", run.SessionID, map[string]any{"pool_id": pool})
		}
		for _, rl := range res.RateLimits {
			if pool != "" {
				_ = c.quota.RecordSnapshot(context.Background(), store.QuotaSnapshot{
					PoolID:         pool,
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

// recordReportedModel fills in the model of a run started on the CLI's own
// default, so the UI can show which model a worker actually used.
func (c *Coordinator) recordReportedModel(run *store.Run, model string) {
	if model == "" || run.Model != "" {
		return
	}
	if err := c.store.SetRunModelIfEmpty(context.Background(), run.ID, model); err != nil {
		slog.Warn("record reported model", "run", run.ID, "err", err)
		return
	}
	run.Model = model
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

// isLocalWorker reports whether agentID running model is a worker declared
// by a model entry, and which alias declares it.
func (c *Coordinator) isLocalWorker(agentID, model string) (string, bool) {
	alias, _, ok := c.cfg.WorkerModel(agentID, model)
	return alias, ok
}

// runPool is the quota pool a run's usage belongs to: the declaring model's
// pool for a declared worker, else the adapter's own pool.
func (c *Coordinator) runPool(ad adapter.AgentAdapter, model string) string {
	if _, mc, ok := c.cfg.WorkerModel(ad.ID(), model); ok && mc.Pool != "" {
		return mc.Pool
	}
	return ad.Pool()
}

// acquireWorkerSlots takes one permit from each gate in order, blocking until
// all are held or ctx is cancelled. It publishes "queued" once if it has to
// wait and "running" when it stops waiting. The returned function releases
// every permit.
func (c *Coordinator) acquireWorkerSlots(ctx context.Context, run *store.Run, ws *store.Workspace, gates ...chan struct{}) (func(), error) {
	held := make([]chan struct{}, 0, len(gates))
	release := func() {
		for _, g := range held {
			<-g
		}
	}
	queued := false
	for _, gate := range gates {
		select {
		case gate <- struct{}{}:
		default:
			if !queued {
				queued = true
				c.publishRunStatus(run, ws, store.RunQueued)
			}
			select {
			case gate <- struct{}{}:
			case <-ctx.Done():
				release()
				return nil, ctx.Err()
			}
		}
		held = append(held, gate)
	}
	if queued {
		c.publishRunStatus(run, ws, store.RunRunning)
	}
	return release, nil
}

func checkpointID(cp *store.Checkpoint) string {
	if cp == nil {
		return ""
	}
	return cp.ID
}
