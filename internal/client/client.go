package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

type FleetInfo struct {
	Agents []adapter.HealthStatus `json:"agents"`
	Models []models.ModelInfo     `json:"models"`
	Quotas []quota.PoolStatus     `json:"quotas"`
}

type HealthResponse struct {
	Status string    `json:"status"`
	Fleet  FleetInfo `json:"fleet"`
}

type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
	sseClient  *http.Client
}

func New(baseURL string) *Client {
	base := strings.TrimRight(baseURL, "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	return &Client{
		baseURL:    base,
		httpClient: &http.Client{Timeout: 10 * time.Minute},
		sseClient:  &http.Client{},
	}
}

func (c *Client) WithHTTPClient(hc *http.Client) *Client {
	if hc != nil {
		c.httpClient = hc
		// Preserve Transport/Jar/CheckRedirect while keeping SSE and long prompts
		// bounded by their request context instead of a short client timeout.
		sseCopy := *hc
		sseCopy.Timeout = 0
		c.sseClient = &sseCopy
	}
	return c
}

// WithToken sets the daemon API token sent as a bearer token on every request.
func (c *Client) WithToken(token string) *Client {
	c.token = token
	return c
}

func (c *Client) BaseURL() string { return c.baseURL }

func (c *Client) authorize(req *http.Request) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
}

func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	var out HealthResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/health", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BootstrapResponse is the daemon's starting state for a UI.
type BootstrapResponse struct {
	DefaultProjectDir    string `json:"default_project_dir"`
	DefaultOrchestrator  string `json:"default_orchestrator"`
	RequireMergeApproval bool   `json:"require_merge_approval"`
	LastActiveProjectID  string `json:"last_active_project_id"`
}

func (c *Client) Bootstrap(ctx context.Context) (*BootstrapResponse, error) {
	var out BootstrapResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/bootstrap", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) CreateSession(ctx context.Context, projectDir, title, orchestrator, model string) (*store.Project, *store.Session, error) {
	var out struct {
		Project *store.Project `json:"project"`
		Session *store.Session `json:"session"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions", map[string]any{
		"project_dir":  projectDir,
		"title":        title,
		"orchestrator": orchestrator,
		"model":        model,
	}, &out)
	if err != nil {
		return nil, nil, err
	}
	return out.Project, out.Session, nil
}

func (c *Client) ListSessions(ctx context.Context, projectID string) ([]*store.Session, error) {
	var out struct {
		Sessions []*store.Session `json:"sessions"`
	}
	path := "/api/v1/sessions?project_id=" + url.QueryEscape(projectID)
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Sessions, nil
}

func (c *Client) GetSession(ctx context.Context, sessionID string) (*store.Session, []*store.Run, error) {
	var out struct {
		Session *store.Session `json:"session"`
		Runs    []*store.Run   `json:"runs"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/sessions/"+url.PathEscape(sessionID), nil, &out); err != nil {
		return nil, nil, err
	}
	return out.Session, out.Runs, nil
}

// Checklist returns a session's progress checklist, or nil when it has none.
func (c *Client) Checklist(ctx context.Context, sessionID string) (*store.Checklist, error) {
	var out struct {
		Checklist *store.Checklist `json:"checklist"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/sessions/"+url.PathEscape(sessionID), nil, &out); err != nil {
		return nil, err
	}
	return out.Checklist, nil
}

func (c *Client) SendPrompt(ctx context.Context, sessionID, prompt string) (*store.Run, error) {
	var out struct {
		Run *store.Run `json:"run"`
	}
	// A prompt request stays open for the whole orchestrator turn, so it uses
	// the untimed client; the caller's context bounds it.
	err := c.doJSONWith(c.sseClient, ctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(sessionID)+"/prompt", map[string]any{
		"prompt": prompt,
	}, &out)
	if err != nil {
		return nil, err
	}
	return out.Run, nil
}

// Attention returns which sessions and projects need the user.
func (c *Client) Attention(ctx context.Context) (attention.Snapshot, error) {
	var out attention.Snapshot
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/attention", nil, &out)
	return out, err
}

// StartPrompt starts an orchestrator turn and returns the running run without
// waiting for it to finish.
func (c *Client) StartPrompt(ctx context.Context, sessionID, prompt string) (*store.Run, error) {
	var out struct {
		Run *store.Run `json:"run"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(sessionID)+"/prompt", map[string]any{
		"prompt": prompt,
		"async":  true,
	}, &out)
	if err != nil {
		return nil, err
	}
	return out.Run, nil
}

// ListTemplates lists the workflow templates for a project, or the global
// ones when projectID is empty.
func (c *Client) ListTemplates(ctx context.Context, projectID string) ([]config.NamedTemplate, error) {
	var out struct {
		Templates []config.NamedTemplate `json:"templates"`
	}
	path := "/api/v1/templates"
	if projectID != "" {
		path += "?project_id=" + url.QueryEscape(projectID)
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Templates, nil
}

// RenderTemplate builds the orchestrator prompt for a template.
func (c *Client) RenderTemplate(ctx context.Context, projectID, name, extra, workspaceName string) (string, error) {
	var out struct {
		Prompt string `json:"prompt"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/templates/"+url.PathEscape(name)+"/render", map[string]any{
		"project_id":     projectID,
		"extra":          extra,
		"workspace_name": workspaceName,
	}, &out)
	return out.Prompt, err
}

func (c *Client) ListProjects(ctx context.Context) ([]*store.Project, error) {
	var out struct {
		Projects []*store.Project `json:"projects"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/projects", nil, &out); err != nil {
		return nil, err
	}
	return out.Projects, nil
}

func (c *Client) GetRun(ctx context.Context, runID string) (*store.Run, error) {
	var out struct {
		Run *store.Run `json:"run"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/runs/"+url.PathEscape(runID), nil, &out); err != nil {
		return nil, err
	}
	return out.Run, nil
}

func (c *Client) ListRunEvents(ctx context.Context, runID string) ([]*store.RunEvent, error) {
	var out struct {
		Events []*store.RunEvent `json:"events"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/runs/"+url.PathEscape(runID)+"/events", nil, &out); err != nil {
		return nil, err
	}
	return out.Events, nil
}

// ListActiveRuns lists queued and running runs across every session.
func (c *Client) ListActiveRuns(ctx context.Context) ([]*store.Run, error) {
	var out struct {
		Runs []*store.Run `json:"runs"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/runs?status=active", nil, &out); err != nil {
		return nil, err
	}
	return out.Runs, nil
}

// WaitRun polls a run every interval until it reaches a terminal status or
// ctx ends, and returns the final run.
func (c *Client) WaitRun(ctx context.Context, runID string, interval time.Duration) (*store.Run, error) {
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		run, err := c.GetRun(ctx, runID)
		if err != nil {
			return nil, err
		}
		if store.IsTerminalRunStatus(run.Status) {
			return run, nil
		}
		select {
		case <-ctx.Done():
			return run, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *Client) SwitchOrchestrator(ctx context.Context, sessionID, agent, model string) (*store.Session, error) {
	var out struct {
		Session *store.Session `json:"session"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(sessionID)+"/orchestrator", map[string]any{
		"agent": agent,
		"model": model,
	}, &out)
	if err != nil {
		return nil, err
	}
	return out.Session, nil
}

// ListDecisions lists a project's decisions, optionally by status.
func (c *Client) ListDecisions(ctx context.Context, projectID, status string) ([]*store.Decision, error) {
	var out struct {
		Decisions []*store.Decision `json:"decisions"`
	}
	path := "/api/v1/decisions?project_id=" + url.QueryEscape(projectID)
	if status != "" {
		path += "&status=" + url.QueryEscape(status)
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Decisions, nil
}

// SessionDecisions lists one session's decisions, optionally by status.
func (c *Client) SessionDecisions(ctx context.Context, sessionID, status string) ([]*store.Decision, error) {
	var out struct {
		Decisions []*store.Decision `json:"decisions"`
	}
	path := "/api/v1/decisions?session_id=" + url.QueryEscape(sessionID)
	if status != "" {
		path += "&status=" + url.QueryEscape(status)
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Decisions, nil
}

// AnswerDecision answers a decision with the option at index option.
func (c *Client) AnswerDecision(ctx context.Context, decisionID string, option int) (*store.Decision, error) {
	var out struct {
		Decision *store.Decision `json:"decision"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/decisions/"+url.PathEscape(decisionID)+"/answer", map[string]any{"option": option}, &out)
	if err != nil {
		return nil, err
	}
	return out.Decision, nil
}

// ResolveSession marks a session resolved, or reopens it.
func (c *Client) ResolveSession(ctx context.Context, sessionID string, resolved bool) (*store.Session, error) {
	var out struct {
		Session *store.Session `json:"session"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(sessionID)+"/resolve", map[string]any{
		"resolved": resolved,
	}, &out)
	if err != nil {
		return nil, err
	}
	return out.Session, nil
}

// ForkSession starts a session linked to sessionID. With a checkpoint ID it
// gets a new worktree holding that checkpoint's files; without one it is a
// side quest and the returned workspace is nil.
func (c *Client) ForkSession(ctx context.Context, sessionID, title, checkpointID string) (*store.Session, *store.Workspace, error) {
	var out struct {
		Session   *store.Session   `json:"session"`
		Workspace *store.Workspace `json:"workspace"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(sessionID)+"/fork", map[string]any{
		"title":         title,
		"checkpoint_id": checkpointID,
	}, &out)
	if err != nil {
		return nil, nil, err
	}
	return out.Session, out.Workspace, nil
}

// GetInstructions returns a project's latest instructions, or a past version
// when version > 0.
func (c *Client) GetInstructions(ctx context.Context, projectID string, version int) (*store.Instructions, error) {
	path := "/api/v1/projects/" + url.PathEscape(projectID) + "/instructions"
	if version > 0 {
		path += "?version=" + strconv.Itoa(version)
	}
	var out struct {
		Instructions *store.Instructions `json:"instructions"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Instructions, nil
}

// UpdateInstructions saves a new version of a project's instructions. It
// fails with a conflict when baseVersion is no longer the latest.
func (c *Client) UpdateInstructions(ctx context.Context, projectID, body string, baseVersion int) (*store.Instructions, error) {
	var out struct {
		Instructions *store.Instructions `json:"instructions"`
	}
	err := c.doJSON(ctx, http.MethodPut, "/api/v1/projects/"+url.PathEscape(projectID)+"/instructions", map[string]any{
		"body":         body,
		"base_version": baseVersion,
	}, &out)
	if err != nil {
		return nil, err
	}
	return out.Instructions, nil
}

// ListInstructionVersions lists every version of a project's instructions,
// newest first.
func (c *Client) ListInstructionVersions(ctx context.Context, projectID string) ([]*store.Instructions, error) {
	var out struct {
		Versions []*store.Instructions `json:"versions"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/projects/"+url.PathEscape(projectID)+"/instructions/versions", nil, &out); err != nil {
		return nil, err
	}
	return out.Versions, nil
}

// ProjectChat returns the project's coordinator conversation, creating it the
// first time.
func (c *Client) ProjectChat(ctx context.Context, projectID string) (*store.Session, error) {
	var out struct {
		Session *store.Session `json:"session"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/projects/"+url.PathEscape(projectID)+"/chat", nil, &out); err != nil {
		return nil, err
	}
	return out.Session, nil
}

// ListReports returns the newest limit session updates for a project,
// oldest first.
func (c *Client) ListReports(ctx context.Context, projectID string, limit int) ([]*store.SessionReport, error) {
	var out struct {
		Reports []*store.SessionReport `json:"reports"`
	}
	path := "/api/v1/projects/" + url.PathEscape(projectID) + "/reports"
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Reports, nil
}

// SetPRWatching turns pull request watching on or off for a project.
func (c *Client) SetPRWatching(ctx context.Context, projectID string, enabled bool) (*store.Project, error) {
	var out struct {
		Project *store.Project `json:"project"`
	}
	if err := c.doJSON(ctx, http.MethodPut, "/api/v1/projects/"+url.PathEscape(projectID)+"/pr-watching", map[string]any{"enabled": enabled}, &out); err != nil {
		return nil, err
	}
	return out.Project, nil
}

// WatchPR starts watching a pull request for a session.
func (c *Client) WatchPR(ctx context.Context, sessionID, pr string) (*store.PRWatch, error) {
	var out struct {
		Watch *store.PRWatch `json:"watch"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(sessionID)+"/prs", map[string]any{"pr": pr}, &out); err != nil {
		return nil, err
	}
	return out.Watch, nil
}

// UnwatchPR stops watching a pull request.
func (c *Client) UnwatchPR(ctx context.Context, watchID string) (*store.PRWatch, error) {
	var out struct {
		Watch *store.PRWatch `json:"watch"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/prs/"+url.PathEscape(watchID)+"/unwatch", nil, &out); err != nil {
		return nil, err
	}
	return out.Watch, nil
}

// ListPRWatches lists a project's watched pull requests.
func (c *Client) ListPRWatches(ctx context.Context, projectID string, activeOnly bool) ([]*store.PRWatch, error) {
	var out struct {
		Watches []*store.PRWatch `json:"watches"`
	}
	path := "/api/v1/prs?project_id=" + url.QueryEscape(projectID)
	if activeOnly {
		path += "&active=true"
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Watches, nil
}

// SnoozeSession snoozes a session until a time, or ends its snooze when
// until is nil.
func (c *Client) SnoozeSession(ctx context.Context, sessionID string, until *time.Time) (*store.Session, error) {
	body := map[string]any{}
	if until != nil {
		body["until"] = until.UTC().Format(time.RFC3339)
	}
	var out struct {
		Session *store.Session `json:"session"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/"+url.PathEscape(sessionID)+"/snooze", body, &out); err != nil {
		return nil, err
	}
	return out.Session, nil
}

// PauseProject pauses a project, cancelling its runs, or resumes it.
func (c *Client) PauseProject(ctx context.Context, projectID string, paused bool) (*store.Project, error) {
	var out struct {
		Project *store.Project `json:"project"`
	}
	if err := c.doJSON(ctx, http.MethodPut, "/api/v1/projects/"+url.PathEscape(projectID)+"/pause", map[string]any{"paused": paused}, &out); err != nil {
		return nil, err
	}
	return out.Project, nil
}

func (c *Client) outputsPath(projectID string) string {
	return "/api/v1/projects/" + url.PathEscape(projectID) + "/outputs"
}

// ListOutputs lists a project's outputs and the folder they live in on the daemon's machine.
func (c *Client) ListOutputs(ctx context.Context, projectID string) ([]*store.Output, string, error) {
	var out struct {
		Outputs []*store.Output `json:"outputs"`
		Dir     string          `json:"dir"`
	}
	if err := c.doJSON(ctx, http.MethodGet, c.outputsPath(projectID), nil, &out); err != nil {
		return nil, "", err
	}
	return out.Outputs, out.Dir, nil
}

// UploadOutput saves a file to a project's outputs.
func (c *Client) UploadOutput(ctx context.Context, projectID, path string, content []byte) (*store.Output, error) {
	var out struct {
		Output *store.Output `json:"output"`
	}
	body := map[string]string{"path": path, "content_base64": base64.StdEncoding.EncodeToString(content)}
	if err := c.doJSON(ctx, http.MethodPost, c.outputsPath(projectID), body, &out); err != nil {
		return nil, err
	}
	return out.Output, nil
}

// DeleteOutput removes a file from a project's outputs.
func (c *Client) DeleteOutput(ctx context.Context, projectID, path string) error {
	return c.doJSON(ctx, http.MethodDelete, c.outputsPath(projectID)+"/file?path="+url.QueryEscape(path), nil, nil)
}

// DownloadOutput returns an output's bytes.
func (c *Client) DownloadOutput(ctx context.Context, projectID, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+c.outputsPath(projectID)+"/file?path="+url.QueryEscape(path), nil)
	if err != nil {
		return nil, err
	}
	c.authorize(req)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", path, err)
	}
	defer resp.Body.Close()
	const limit = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", path, err)
	}
	if len(raw) > limit {
		return nil, fmt.Errorf("download %s exceeds %d bytes", path, limit)
	}
	if resp.StatusCode >= 300 {
		var errPayload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errPayload) == nil && errPayload.Error != "" {
			return nil, fmt.Errorf("%s", errPayload.Error)
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func (c *Client) CancelRun(ctx context.Context, runID string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/runs/"+url.PathEscape(runID)+"/cancel", nil, nil)
}

func (c *Client) ListWorkspaces(ctx context.Context, projectID string) ([]*store.Workspace, error) {
	var out struct {
		Workspaces []*store.Workspace `json:"workspaces"`
	}
	path := "/api/v1/workspaces?project_id=" + url.QueryEscape(projectID)
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Workspaces, nil
}

func (c *Client) CreateCheckpoint(ctx context.Context, workspaceID, summary string) (*store.Checkpoint, error) {
	var out struct {
		Checkpoint *store.Checkpoint `json:"checkpoint"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/workspaces/"+url.PathEscape(workspaceID)+"/checkpoints", map[string]string{"summary": summary}, &out)
	return out.Checkpoint, err
}

// BeginInteractive locks a worktree for an interactive session.
func (c *Client) BeginInteractive(ctx context.Context, workspaceID string) (*store.InteractiveLease, error) {
	var out struct {
		Lease *store.InteractiveLease `json:"lease"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/workspaces/"+url.PathEscape(workspaceID)+"/interactive", nil, &out); err != nil {
		return nil, err
	}
	if out.Lease == nil {
		return nil, fmt.Errorf("daemon returned no lease")
	}
	return out.Lease, nil
}

// BeginAttach prepares to resume a session's or worker run's conversation
// interactively. End it with EndInteractive.
func (c *Client) BeginAttach(ctx context.Context, id string) (*store.InteractiveLease, error) {
	var out struct {
		Lease *store.InteractiveLease `json:"lease"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/attach/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	if out.Lease == nil {
		return nil, fmt.Errorf("daemon returned no lease")
	}
	return out.Lease, nil
}

// EndInteractive checkpoints any changes and releases the lease's lock. The
// checkpoint is nil when nothing changed.
func (c *Client) EndInteractive(ctx context.Context, workspaceID, leaseID string) (*store.Checkpoint, error) {
	var out struct {
		Checkpoint *store.Checkpoint `json:"checkpoint"`
	}
	path := "/api/v1/workspaces/" + url.PathEscape(workspaceID) + "/interactive/" + url.PathEscape(leaseID) + "/end"
	err := c.doJSON(ctx, http.MethodPost, path, nil, &out)
	return out.Checkpoint, err
}

func (c *Client) WorkspaceDiff(ctx context.Context, workspaceID, against string) (stat, patch string, err error) {
	var out struct {
		Stat  string `json:"stat"`
		Patch string `json:"patch"`
	}
	path := "/api/v1/workspaces/" + url.PathEscape(workspaceID) + "/diff"
	if against != "" {
		path += "?against=" + url.QueryEscape(against)
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return "", "", err
	}
	return out.Stat, out.Patch, nil
}

func (c *Client) HandoffWorkspace(ctx context.Context, workspaceID, sessionID, toAgent, model, instruction string, async bool) (map[string]any, error) {
	var out map[string]any
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/workspaces/"+url.PathEscape(workspaceID)+"/handoff", map[string]any{
		"session_id":  sessionID,
		"to_agent":    toAgent,
		"model":       model,
		"instruction": instruction,
		"async":       async,
	}, &out)
	return out, err
}

func (c *Client) ListMerges(ctx context.Context, projectID, status string) ([]*store.PendingMerge, error) {
	var out struct {
		Merges []*store.PendingMerge `json:"merges"`
	}
	q := url.Values{}
	q.Set("project_id", projectID)
	if status != "" {
		q.Set("status", status)
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/merges?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Merges, nil
}

func (c *Client) ApproveMerge(ctx context.Context, mergeID string) (string, error) {
	var out struct {
		CommitSHA string `json:"commit_sha"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/merges/"+url.PathEscape(mergeID)+"/approve", nil, &out); err != nil {
		return "", err
	}
	return out.CommitSHA, nil
}

func (c *Client) RejectMerge(ctx context.Context, mergeID string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/merges/"+url.PathEscape(mergeID)+"/reject", nil, nil)
}

func (c *Client) ListMemory(ctx context.Context, projectID, query, kind, status string) ([]*store.MemoryEntry, error) {
	var out struct {
		Entries []*store.MemoryEntry `json:"entries"`
	}
	q := url.Values{}
	q.Set("project_id", projectID)
	if query != "" {
		q.Set("q", query)
	}
	if kind != "" {
		q.Set("kind", kind)
	}
	if status != "" {
		q.Set("status", status)
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/memory?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Entries, nil
}

func (c *Client) PutMemory(ctx context.Context, projectID, topicKey, kind, content string, tags []string) (*store.MemoryEntry, error) {
	var out struct {
		Entry *store.MemoryEntry `json:"entry"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/memory", map[string]any{
		"project_id": projectID,
		"topic_key":  topicKey,
		"kind":       kind,
		"content":    content,
		"tags":       tags,
	}, &out)
	if err != nil {
		return nil, err
	}
	return out.Entry, nil
}

func (c *Client) PromoteMemory(ctx context.Context, id, status string) (*store.MemoryEntry, error) {
	var out struct {
		Entry *store.MemoryEntry `json:"entry"`
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/memory/"+url.PathEscape(id)+"/promote", map[string]any{
		"status": status,
	}, &out)
	if err != nil {
		return nil, err
	}
	return out.Entry, nil
}

func (c *Client) QuotaSummary(ctx context.Context) ([]quota.PoolStatus, error) {
	var out struct {
		Pools []quota.PoolStatus `json:"pools"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/quota", nil, &out); err != nil {
		return nil, err
	}
	return out.Pools, nil
}

func (c *Client) CalibrateQuota(ctx context.Context, poolID, windowKind, resetsIn string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/quota/"+url.PathEscape(poolID)+"/calibrate", map[string]any{
		"window_kind": windowKind,
		"resets_in":   resetsIn,
	}, nil)
}

func (c *Client) ProbeQuotas(ctx context.Context) ([]quota.ProbeResult, error) {
	var out struct {
		Results []quota.ProbeResult `json:"results"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/quota/probe", nil, &out); err != nil {
		return nil, err
	}
	return out.Results, nil
}

// StreamEvents subscribes to the daemon's SSE event stream until ctx is cancelled.
func (c *Client) StreamEvents(ctx context.Context, sessionID string) (<-chan events.Envelope, error) {
	u := c.baseURL + "/api/v1/events"
	if sessionID != "" {
		u += "?session_id=" + url.QueryEscape(sessionID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	c.authorize(req)

	resp, err := c.sseClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connect SSE %s: %w", u, err)
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, fmt.Errorf("SSE HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	ch := make(chan events.Envelope, 64)
	go func() {
		defer resp.Body.Close()
		defer close(ch)

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 32*1024), 4*1024*1024)
		var eventName string
		var dataLines []string

		flush := func() {
			if len(dataLines) == 0 {
				eventName = ""
				return
			}
			raw := strings.Join(dataLines, "\n")
			dataLines = nil
			if eventName == "connected" {
				eventName = ""
				return
			}
			var env events.Envelope
			if err := json.Unmarshal([]byte(raw), &env); err == nil {
				if env.Type == "" {
					env.Type = eventName
				}
				select {
				case ch <- env:
				case <-ctx.Done():
				}
			}
			eventName = ""
		}

		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				flush()
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if strings.HasPrefix(line, "event:") {
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		flush()
		if err := scanner.Err(); err != nil && ctx.Err() == nil {
			slog.Warn("SSE stream scan error", "session_id", sessionID, "err", err)
		}
	}()
	return ch, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, dst any) error {
	return c.doJSONWith(c.httpClient, ctx, method, path, body, dst)
}

func (c *Client) doJSONWith(hc *http.Client, ctx context.Context, method, path string, body any, dst any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("build request %s %s: %w", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.authorize(req)

	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	const maxResponseBytes = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read response %s %s: %w", method, path, err)
	}
	if len(raw) > maxResponseBytes {
		return fmt.Errorf("response %s %s exceeds %d byte limit", method, path, maxResponseBytes)
	}
	if resp.StatusCode >= 300 {
		var errPayload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errPayload) == nil && errPayload.Error != "" {
			return fmt.Errorf("%s", errPayload.Error)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if dst != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, dst); err != nil {
			return fmt.Errorf("decode response %s %s: %w", method, path, err)
		}
	}
	return nil
}
