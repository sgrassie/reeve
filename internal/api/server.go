package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
	"github.com/stuart/reeve/web"
)

const (
	maxJSONBodyBytes  = 4 << 20
	maxSSESubscribers = 64
)

type Server struct {
	coord             *coordinator.Coordinator
	mux               *http.ServeMux
	defaultProjectDir string
	authToken         string
	devCORS           bool
	sseCount          atomic.Int32
}

func NewServer(coord *coordinator.Coordinator) *Server {
	cwd, _ := os.Getwd()
	s := &Server{
		coord:             coord,
		mux:               http.NewServeMux(),
		defaultProjectDir: cwd,
	}
	s.routes()
	return s
}

func (s *Server) WithDefaultProjectDir(dir string) *Server {
	if dir != "" {
		s.defaultProjectDir = dir
	}
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Cross-origin access is only for local frontend development (daemon.dev_cors).
	if origin := r.Header.Get("Origin"); s.devCORS && (strings.HasPrefix(origin, "http://127.0.0.1:") || strings.HasPrefix(origin, "http://localhost:")) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if !s.authorize(w, r) {
		return
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	// Scoped MCP server for orchestrator and worker runs.
	s.mux.Handle("/mcp/", s.coord.MCPServer())

	// Live SSE stream for TUI and Vue 3 Web UI.
	s.mux.HandleFunc("GET /api/v1/events", s.handleSSE)

	// Health, bootstrap & fleet overview.
	s.mux.HandleFunc("GET /api/v1/bootstrap", s.handleBootstrap)
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/v1/templates", s.handleListTemplates)
	s.mux.HandleFunc("POST /api/v1/templates/{name}/render", s.handleRenderTemplate)

	// Projects & sessions.
	s.mux.HandleFunc("GET /api/v1/fs/browse", s.handleBrowseFS)
	s.mux.HandleFunc("GET /api/v1/projects", s.handleListProjects)
	s.mux.HandleFunc("POST /api/v1/projects", s.handleAddProject)
	s.mux.HandleFunc("PUT /api/v1/projects/active", s.handleSetActiveProject)
	s.mux.HandleFunc("GET /api/v1/sessions", s.handleListSessions)
	s.mux.HandleFunc("POST /api/v1/sessions", s.handleCreateSession)
	s.mux.HandleFunc("GET /api/v1/sessions/{id}", s.handleGetSession)
	s.mux.HandleFunc("POST /api/v1/sessions/{id}/recommend", s.handleRecommend)
	s.mux.HandleFunc("POST /api/v1/sessions/{id}/prompt", s.handleSendPrompt)
	s.mux.HandleFunc("POST /api/v1/sessions/{id}/orchestrator", s.handleSwitchOrchestrator)

	// Runs.
	s.mux.HandleFunc("GET /api/v1/runs", s.handleListRuns)
	s.mux.HandleFunc("GET /api/v1/runs/{id}", s.handleGetRun)
	s.mux.HandleFunc("GET /api/v1/runs/{id}/events", s.handleGetRunEvents)
	s.mux.HandleFunc("POST /api/v1/runs/{id}/cancel", s.handleCancelRun)

	// Workspaces & handoffs & merges.
	s.mux.HandleFunc("GET /api/v1/workspaces", s.handleListWorkspaces)
	s.mux.HandleFunc("GET /api/v1/workspaces/{id}/diff", s.handleWorkspaceDiff)
	s.mux.HandleFunc("POST /api/v1/workspaces/{id}/handoff", s.handleWorkspaceHandoff)
	s.mux.HandleFunc("GET /api/v1/workspaces/{id}/checkpoints", s.handleListCheckpoints)
	s.mux.HandleFunc("POST /api/v1/workspaces/{id}/checkpoints", s.handleCreateCheckpoint)
	s.mux.HandleFunc("GET /api/v1/workspaces/{id}/checkpoints/diff", s.handleCheckpointDiff)
	s.mux.HandleFunc("POST /api/v1/workspaces/{id}/rollback", s.handleWorkspaceRollback)
	s.mux.HandleFunc("GET /api/v1/merges", s.handleListMerges)
	s.mux.HandleFunc("POST /api/v1/merges/{id}/approve", s.handleApproveMerge)
	s.mux.HandleFunc("POST /api/v1/merges/{id}/reject", s.handleRejectMerge)

	// Shared project memory.
	s.mux.HandleFunc("GET /api/v1/memory", s.handleListOrSearchMemory)
	s.mux.HandleFunc("POST /api/v1/memory", s.handlePutMemory)
	s.mux.HandleFunc("POST /api/v1/memory/{id}/promote", s.handlePromoteMemory)

	// Quotas & local model probes.
	s.mux.HandleFunc("GET /api/v1/quota", s.handleQuotaSummary)
	s.mux.HandleFunc("POST /api/v1/quota/probe", s.handleQuotaProbe)
	s.mux.HandleFunc("POST /api/v1/quota/{pool}/calibrate", s.handleQuotaCalibrate)
	s.mux.HandleFunc("POST /api/v1/models/{alias}/probe", s.handleModelProbe)

	// Embedded Vue 3 SPA fallback.
	if distFS, err := web.FS(); err == nil {
		s.mux.Handle("/", spaHandler(distFS))
	}
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	cfg := s.coord.Config()
	lastActiveProjectID, err := s.coord.LastActiveProjectID(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"default_project_dir":    s.defaultProjectDir,
		"default_orchestrator":   cfg.Daemon.DefaultOrchestrator,
		"require_merge_approval": cfg.Daemon.MergeApprovalRequired(),
		"last_active_project_id": lastActiveProjectID,
	})
}

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	templates, err := s.coord.Templates(r.Context(), r.URL.Query().Get("project_id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": templates})
}

func (s *Server) handleRenderTemplate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID     string `json:"project_id"`
		Extra         string `json:"extra"`
		WorkspaceName string `json:"workspace_name"`
	}
	if !decodeJSON(w, r, &body, true) {
		return
	}
	prompt, err := s.coord.RenderTemplate(r.Context(), body.ProjectID, r.PathValue("name"), body.Extra, body.WorkspaceName)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"prompt": prompt})
}

func spaHandler(distFS fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(distFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/mcp/") {
			http.NotFound(w, r)
			return
		}
		cleanPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if cleanPath != "" && cleanPath != "." {
			if f, err := distFS.Open(cleanPath); err == nil {
				_ = f.Close()
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		indexBytes, err := fs.ReadFile(distFS, "index.html")
		if err != nil {
			http.Error(w, "embedded web UI missing", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		_, _ = w.Write(indexBytes)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	fleet, err := s.coord.ListAgents(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"fleet":  fleet,
	})
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	if s.sseCount.Add(1) > maxSSESubscribers {
		s.sseCount.Add(-1)
		writeErr(w, http.StatusTooManyRequests, errors.New("too many concurrent event streams"))
		return
	}
	defer s.sseCount.Add(-1)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	sessionFilter := r.URL.Query().Get("session_id")
	subID, ch := s.coord.Bus().Subscribe(128)
	defer s.coord.Bus().Unsubscribe(subID)

	if _, err := fmt.Fprintf(w, "event: connected\ndata: {\"ok\":true}\n\n"); err != nil {
		return
	}
	flusher.Flush()

	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case env, open := <-ch:
			if !open {
				return
			}
			if sessionFilter != "" && env.SessionID != "" && env.SessionID != sessionFilter {
				continue
			}
			b, err := json.Marshal(env)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", env.Type, string(b)); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projs, err := s.coord.Store().ListProjects(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": projs})
}

func (s *Server) handleAddProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RootPath     string `json:"root_path"`
		Orchestrator string `json:"orchestrator"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	dir := strings.TrimSpace(body.RootPath)
	if dir == "" {
		writeErr(w, http.StatusBadRequest, errors.New("root_path is required"))
		return
	}
	proj, ws, err := s.coord.EnsureProject(r.Context(), dir, body.Orchestrator)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"project": proj, "workspace": ws})
}

func (s *Server) handleSetActiveProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string `json:"project_id"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	projectID := strings.TrimSpace(body.ProjectID)
	if projectID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("project_id is required"))
		return
	}
	proj, err := s.coord.SetActiveProject(r.Context(), projectID)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active_project_id": proj.ID,
		"project":           proj,
	})
}

func (s *Server) handleBrowseFS(w http.ResponseWriter, r *http.Request) {
	home, _ := os.UserHomeDir()
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	showHidden := r.URL.Query().Get("show_hidden") == "true"

	if rawPath == "" {
		if s.defaultProjectDir != "" {
			rawPath = filepath.Dir(s.defaultProjectDir)
		} else {
			rawPath = home
		}
	}
	if strings.HasPrefix(rawPath, "~") && home != "" {
		if rawPath == "~" {
			rawPath = home
		} else if strings.HasPrefix(rawPath, "~/") {
			rawPath = filepath.Join(home, rawPath[2:])
		}
	}

	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	info, err := os.Stat(absPath)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !info.IsDir() {
		absPath = filepath.Dir(absPath)
	}

	dirEntries, err := os.ReadDir(absPath)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	type browseEntry struct {
		Name      string `json:"name"`
		Path      string `json:"path"`
		IsGitRepo bool   `json:"is_git_repo"`
	}

	entries := make([]browseEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if !de.IsDir() {
			// Follow symlinks that point to directories.
			if de.Type()&os.ModeSymlink == 0 {
				continue
			}
			fi, err := os.Stat(filepath.Join(absPath, name))
			if err != nil || !fi.IsDir() {
				continue
			}
		}
		full := filepath.Join(absPath, name)
		entries = append(entries, browseEntry{
			Name:      name,
			Path:      full,
			IsGitRepo: hasGitDir(full),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsGitRepo != entries[j].IsGitRepo {
			return entries[i].IsGitRepo
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	parent := filepath.Dir(absPath)
	if parent == absPath {
		parent = ""
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"path":        absPath,
		"parent":      parent,
		"home":        home,
		"is_git_repo": hasGitDir(absPath),
		"entries":     entries,
	})
}

func hasGitDir(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	projectID := r.URL.Query().Get("project_id")
	if projectID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("project_id is required"))
		return
	}
	sessions, err := s.coord.Store().ListSessions(r.Context(), projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectDir   string `json:"project_dir"`
		Title        string `json:"title"`
		Orchestrator string `json:"orchestrator"`
		Model        string `json:"model"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	if body.ProjectDir == "" {
		writeErr(w, http.StatusBadRequest, errors.New("project_dir is required"))
		return
	}
	proj, sess, err := s.coord.CreateSession(r.Context(), body.ProjectDir, body.Title, body.Orchestrator, body.Model)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"project": proj, "session": sess})
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sess, err := s.coord.Store().GetSession(r.Context(), id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	runs, err := s.coord.Store().ListRunsBySession(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if runs == nil {
		runs = []*store.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess, "runs": runs})
}

func (s *Server) handleRecommend(w http.ResponseWriter, r *http.Request) {
	sess, err := s.coord.Store().GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var body struct {
		Prompt string `json:"prompt"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	if strings.TrimSpace(body.Prompt) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("prompt is required"))
		return
	}
	rec, err := s.coord.RecommendAgent(r.Context(), sess.ProjectID, body.Prompt)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleSendPrompt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Prompt string `json:"prompt"`
		// Async returns the running run at once instead of holding the
		// request open for the whole turn.
		Async bool `json:"async"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	if strings.TrimSpace(body.Prompt) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("prompt is required"))
		return
	}
	send := s.coord.SendPrompt
	if body.Async {
		send = s.coord.StartPrompt
	}
	run, err := send(r.Context(), id, body.Prompt)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		if errors.Is(err, coordinator.ErrSessionBusy) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run})
}

func (s *Server) handleSwitchOrchestrator(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Agent string `json:"agent"`
		Model string `json:"model"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	sess, err := s.coord.SwitchOrchestrator(r.Context(), id, body.Agent, body.Model)
	if err != nil {
		if errors.Is(err, coordinator.ErrSessionBusy) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess})
}

// handleListRuns lists runs across all sessions. Only status=active (queued or
// running) is supported, so the listing stays small.
func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	if status := r.URL.Query().Get("status"); status != "active" {
		writeErr(w, http.StatusBadRequest, errors.New("status=active is required"))
		return
	}
	runs, err := s.coord.Store().ListActiveRuns(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.coord.Store().GetRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run})
}

func (s *Server) handleGetRunEvents(w http.ResponseWriter, r *http.Request) {
	evs, err := s.coord.Store().ListRunEvents(r.Context(), r.PathValue("id"), 0)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	if err := s.coord.CancelRun(r.Context(), r.PathValue("id")); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
}

func (s *Server) handleListWorkspaces(w http.ResponseWriter, r *http.Request) {
	projectID := r.URL.Query().Get("project_id")
	if projectID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("project_id is required"))
		return
	}
	list, err := s.coord.ListWorkspaces(r.Context(), projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workspaces": list})
}

func (s *Server) handleWorkspaceDiff(w http.ResponseWriter, r *http.Request) {
	ws, err := s.coord.Store().GetWorkspace(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	against := r.URL.Query().Get("against")
	stat, patch, err := s.coord.DiffWorkspace(r.Context(), ws.ProjectID, ws.Name, against)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workspace": ws.Name, "stat": stat, "patch": patch})
}

func (s *Server) handleWorkspaceHandoff(w http.ResponseWriter, r *http.Request) {
	ws, err := s.coord.Store().GetWorkspace(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var body struct {
		SessionID   string `json:"session_id"`
		ToAgent     string `json:"to_agent"`
		Model       string `json:"model"`
		Instruction string `json:"instruction"`
		Async       bool   `json:"async"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	if strings.TrimSpace(body.SessionID) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("session_id is required"))
		return
	}
	sess, err := s.coord.Store().GetSession(r.Context(), body.SessionID)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if sess.ProjectID != ws.ProjectID {
		writeErr(w, http.StatusBadRequest, errors.New("session does not belong to workspace project"))
		return
	}
	res, err := s.coord.Handoff(r.Context(), mcpserver.RunScope{
		ProjectID:   ws.ProjectID,
		SessionID:   body.SessionID,
		WorkspaceID: ws.ID,
		AgentID:     "user",
		Role:        store.RoleOrchestrator,
	}, mcpserver.HandoffInput{
		WorkspaceName: ws.Name,
		ToAgent:       body.ToAgent,
		Model:         body.Model,
		Instruction:   body.Instruction,
		Async:         body.Async,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListCheckpoints(w http.ResponseWriter, r *http.Request) {
	ws, err := s.coord.Store().GetWorkspace(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	cps, err := s.coord.Store().ListCheckpoints(r.Context(), ws.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if cps == nil {
		cps = []*store.Checkpoint{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"checkpoints": cps})
}

func (s *Server) handleCreateCheckpoint(w http.ResponseWriter, r *http.Request) {
	ws, err := s.coord.Store().GetWorkspace(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var body struct {
		Summary string `json:"summary"`
	}
	if !decodeJSON(w, r, &body, true) {
		return
	}
	cp, err := s.coord.CreateManualCheckpoint(r.Context(), ws, body.Summary)
	if err != nil {
		if errors.Is(err, store.ErrWorkspaceLock) {
			writeErr(w, http.StatusConflict, err)
		} else {
			writeStoreErr(w, err)
		}
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"checkpoint": cp})
}

// handleCheckpointDiff compares a checkpoint to another checkpoint or, when to is omitted, the live workspace.
func (s *Server) handleCheckpointDiff(w http.ResponseWriter, r *http.Request) {
	from := r.URL.Query().Get("from")
	if from == "" {
		writeErr(w, http.StatusBadRequest, errors.New("from checkpoint ID is required"))
		return
	}
	ws, err := s.coord.Store().GetWorkspace(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	stat, patch, err := s.coord.CompareCheckpoints(r.Context(), ws, from, r.URL.Query().Get("to"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stat": stat, "patch": patch})
}

func (s *Server) handleWorkspaceRollback(w http.ResponseWriter, r *http.Request) {
	ws, err := s.coord.Store().GetWorkspace(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var body struct {
		CheckpointID string `json:"checkpoint_id"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	if err := s.coord.RollbackWorkspace(r.Context(), ws.ProjectID, ws.Name, body.CheckpointID); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rolled_back": true})
}

func (s *Server) handleListMerges(w http.ResponseWriter, r *http.Request) {
	projectID := r.URL.Query().Get("project_id")
	status := r.URL.Query().Get("status")
	merges, err := s.coord.Store().ListPendingMerges(r.Context(), projectID, status)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"merges": merges})
}

func (s *Server) handleApproveMerge(w http.ResponseWriter, r *http.Request) {
	sha, err := s.coord.ApproveMerge(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approved": true, "commit_sha": sha})
}

func (s *Server) handleRejectMerge(w http.ResponseWriter, r *http.Request) {
	if err := s.coord.RejectMerge(r.Context(), r.PathValue("id")); err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rejected": true})
}

func (s *Server) handleListOrSearchMemory(w http.ResponseWriter, r *http.Request) {
	projectID := r.URL.Query().Get("project_id")
	if projectID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("project_id is required"))
		return
	}
	q := r.URL.Query().Get("q")
	kind := r.URL.Query().Get("kind")
	status := r.URL.Query().Get("status")

	var (
		entries []*store.MemoryEntry
		err     error
	)
	if strings.TrimSpace(q) != "" {
		entries, err = s.coord.Store().SearchMemory(r.Context(), projectID, q, kind, status, 30)
	} else {
		entries, err = s.coord.Store().ListMemory(r.Context(), projectID, "", kind, status, 50)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handlePutMemory(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string   `json:"project_id"`
		TopicKey  string   `json:"topic_key"`
		Kind      string   `json:"kind"`
		Content   string   `json:"content"`
		Tags      []string `json:"tags"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	// User-created memory entries are canonical directly.
	entry, err := s.coord.Store().PutMemory(r.Context(), &store.MemoryEntry{
		ProjectID:   body.ProjectID,
		TopicKey:    body.TopicKey,
		Kind:        body.Kind,
		Status:      store.MemoryStatusCanonical,
		Content:     body.Content,
		Tags:        body.Tags,
		AuthorAgent: "user",
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"entry": entry})
}

func (s *Server) handlePromoteMemory(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Status string `json:"status"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	if body.Status != store.MemoryStatusCanonical && body.Status != store.MemoryStatusArchived && body.Status != store.MemoryStatusDraft {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid status %q", body.Status))
		return
	}
	entry, err := s.coord.Store().PromoteMemory(r.Context(), r.PathValue("id"), body.Status)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entry": entry})
}

func (s *Server) handleQuotaSummary(w http.ResponseWriter, r *http.Request) {
	summary, err := s.coord.Quota().Summary(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	offload, err := s.coord.Quota().OffloadWindows(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pools": summary, "offload": offload})
}

func (s *Server) handleQuotaProbe(w http.ResponseWriter, r *http.Request) {
	results := s.coord.ProbeQuotas(r.Context())
	summary, err := s.coord.Quota().Summary(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "pools": summary})
}

func (s *Server) handleQuotaCalibrate(w http.ResponseWriter, r *http.Request) {
	poolID := r.PathValue("pool")
	var body struct {
		WindowKind     string   `json:"window_kind"`
		ResetsIn       string   `json:"resets_in"`
		ResetsAt       string   `json:"resets_at"`
		UtilizationPct *float64 `json:"utilization_pct"`
	}
	if !decodeJSON(w, r, &body, false) {
		return
	}
	var resetsAt time.Time
	if body.ResetsAt != "" {
		t, err := time.Parse(time.RFC3339, body.ResetsAt)
		if err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid resets_at: %w", err))
			return
		}
		resetsAt = t
	} else if body.ResetsIn != "" {
		d, err := time.ParseDuration(body.ResetsIn)
		if err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid resets_in: %w", err))
			return
		}
		resetsAt = time.Now().UTC().Add(d)
	} else {
		writeErr(w, http.StatusBadRequest, errors.New("resets_in or resets_at is required"))
		return
	}
	if err := s.coord.Quota().CalibrateReset(r.Context(), poolID, body.WindowKind, resetsAt, body.UtilizationPct, quota.SourceManual); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pool_id": poolID, "resets_at": resetsAt})
}

func (s *Server) handleModelProbe(w http.ResponseWriter, r *http.Request) {
	alias := r.PathValue("alias")
	if _, ok := s.coord.Config().Models[alias]; !ok {
		writeErr(w, http.StatusNotFound, fmt.Errorf("unknown model alias %q", alias))
		return
	}
	meta, err := s.coord.Models().ProbeLlamaServer(r.Context(), alias)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"meta": meta})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, allowEOF bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	err := json.NewDecoder(r.Body).Decode(dst)
	if err == nil || (allowEOF && errors.Is(err, io.EOF)) {
		return true
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d bytes", maxJSONBodyBytes))
		return false
	}
	writeErr(w, http.StatusBadRequest, err)
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func writeStoreErr(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrWorkspaceLock) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeErr(w, http.StatusInternalServerError, err)
}

func writeStoreOrBadReq(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrWorkspaceLock) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	writeErr(w, http.StatusBadRequest, err)
}
