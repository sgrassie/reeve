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
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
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

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	cfg := s.coord.Config()
	lastActiveProjectID, err := s.coord.LastActiveProjectID(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, BootstrapResponse{
		DefaultProjectDir:    s.defaultProjectDir,
		DefaultOrchestrator:  cfg.Daemon.DefaultOrchestrator,
		RequireMergeApproval: cfg.Daemon.MergeApprovalRequired(),
		LastActiveProjectID:  lastActiveProjectID,
	})
}

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	templates, err := s.coord.Templates(r.Context(), r.URL.Query().Get("project_id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, TemplateListResponse{Templates: nonNil(templates)})
}

func (s *Server) handleRenderTemplate(w http.ResponseWriter, r *http.Request) {
	var body RenderTemplateRequest
	if !decodeJSON(w, r, &body, true) {
		return
	}
	prompt, err := s.coord.RenderTemplate(r.Context(), body.ProjectID, r.PathValue("name"), body.Extra, body.WorkspaceName)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RenderTemplateResponse{Prompt: prompt})
}

// handleAttention returns which sessions and projects need the user. The
// same snapshot is pushed as an "attention.changed" SSE event when it changes.
func (s *Server) handleAttention(w http.ResponseWriter, r *http.Request) {
	snap, err := s.coord.Attention(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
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
	fleet, err := s.coord.Fleet(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, HealthResponse{Status: "ok", Fleet: fleet})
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
	writeJSON(w, http.StatusOK, ProjectListResponse{Projects: nonNil(projs)})
}

func (s *Server) handleGetInstructions(w http.ResponseWriter, r *http.Request) {
	version := 0
	if raw := r.URL.Query().Get("version"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("version must be a positive whole number"))
			return
		}
		version = n
	}
	in, err := s.coord.Instructions(r.Context(), r.PathValue("id"), version)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, InstructionsResponse{Instructions: in, MaxBytes: store.MaxInstructionsBytes})
}

func (s *Server) handleUpdateInstructions(w http.ResponseWriter, r *http.Request) {
	var body UpdateInstructionsRequest
	if !decodeJSON(w, r, &body, false) {
		return
	}
	in, err := s.coord.UpdateInstructions(r.Context(), r.PathValue("id"), body.Body, body.BaseVersion)
	if err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusOK, InstructionsResponse{Instructions: in, MaxBytes: store.MaxInstructionsBytes})
}

func (s *Server) handleListInstructionVersions(w http.ResponseWriter, r *http.Request) {
	versions, err := s.coord.InstructionVersions(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, InstructionVersionsResponse{Versions: nonNil(versions)})
}

func (s *Server) handleProjectChat(w http.ResponseWriter, r *http.Request) {
	sess, err := s.coord.ProjectSession(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, SessionResponse{Session: sess})
}

func (s *Server) handleListReports(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("limit must be a positive whole number"))
			return
		}
		limit = min(n, 500)
	}
	reports, err := s.coord.ListReports(r.Context(), store.ReportFilter{ProjectID: r.PathValue("id"), Limit: limit})
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ReportListResponse{Reports: nonNil(reports)})
}

func (s *Server) handleSetPRWatching(w http.ResponseWriter, r *http.Request) {
	var body SetPRWatchingRequest
	if !decodeJSON(w, r, &body, false) {
		return
	}
	id := r.PathValue("id")
	if err := s.coord.SetProjectWatchPRs(r.Context(), id, body.Enabled); err != nil {
		writeStoreErr(w, err)
		return
	}
	proj, err := s.coord.Store().GetProject(r.Context(), id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ProjectResponse{Project: proj})
}

func (s *Server) handleListPRWatches(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	watches, err := s.coord.ListPRWatches(r.Context(), store.PRWatchFilter{
		ProjectID: q.Get("project_id"), SessionID: q.Get("session_id"), ActiveOnly: q.Get("active") == "true",
	})
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, PRWatchListResponse{Watches: nonNil(watches)})
}

func (s *Server) handleWatchPR(w http.ResponseWriter, r *http.Request) {
	var body WatchPRRequest
	if !decodeJSON(w, r, &body, false) {
		return
	}
	watch, err := s.coord.WatchPR(r.Context(), r.PathValue("id"), body.PR)
	if err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, PRWatchResponse{Watch: watch})
}

func (s *Server) handleUnwatchPR(w http.ResponseWriter, r *http.Request) {
	watch, err := s.coord.UnwatchPR(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, PRWatchResponse{Watch: watch})
}

func (s *Server) handleSnoozeSession(w http.ResponseWriter, r *http.Request) {
	var body SnoozeSessionRequest
	if !decodeJSON(w, r, &body, false) {
		return
	}
	id := r.PathValue("id")
	var sess *store.Session
	var err error
	if body.Until == "" {
		sess, err = s.coord.UnsnoozeSession(r.Context(), id)
	} else {
		until, perr := time.Parse(time.RFC3339, body.Until)
		if perr != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("until must be an RFC 3339 time: %w", perr))
			return
		}
		sess, err = s.coord.SnoozeSession(r.Context(), id, until)
	}
	if err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusOK, SessionResponse{Session: sess})
}

func (s *Server) handlePauseProject(w http.ResponseWriter, r *http.Request) {
	var body PauseProjectRequest
	if !decodeJSON(w, r, &body, false) {
		return
	}
	proj, err := s.coord.PauseProject(r.Context(), r.PathValue("id"), body.Paused)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ProjectResponse{Project: proj})
}

func (s *Server) handleAddProject(w http.ResponseWriter, r *http.Request) {
	var body AddProjectRequest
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
	writeJSON(w, http.StatusCreated, AddProjectResponse{Project: proj, Workspace: ws})
}

func (s *Server) handleSetActiveProject(w http.ResponseWriter, r *http.Request) {
	var body SetActiveProjectRequest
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
	writeJSON(w, http.StatusOK, SetActiveProjectResponse{ActiveProjectID: proj.ID, Project: proj})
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

	entries := make([]BrowseEntry, 0, len(dirEntries))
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
		entries = append(entries, BrowseEntry{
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

	writeJSON(w, http.StatusOK, BrowseResponse{
		Path:      absPath,
		Parent:    parent,
		Home:      home,
		IsGitRepo: hasGitDir(absPath),
		Entries:   entries,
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
	writeJSON(w, http.StatusOK, SessionListResponse{Sessions: nonNil(sessions)})
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var body CreateSessionRequest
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
	writeJSON(w, http.StatusCreated, CreateSessionResponse{Project: proj, Session: sess})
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
	checklist, err := s.coord.Checklist(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, SessionDetailResponse{Session: sess, Runs: nonNil(runs), Checklist: checklist})
}

func (s *Server) handleRecommend(w http.ResponseWriter, r *http.Request) {
	sess, err := s.coord.Store().GetSession(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var body PromptRequest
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
	var body PromptRequest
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
		if errors.Is(err, coordinator.ErrSessionBusy) || errors.Is(err, coordinator.ErrProjectPaused) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, RunResponse{Run: run})
}

func (s *Server) handleSwitchOrchestrator(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body SwitchOrchestratorRequest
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
	writeJSON(w, http.StatusOK, SessionResponse{Session: sess})
}

func (s *Server) handleListDecisions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.DecisionFilter{SessionID: q.Get("session_id"), ProjectID: q.Get("project_id"), Status: q.Get("status")}
	if f.SessionID == "" && f.ProjectID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("session_id or project_id is required"))
		return
	}
	if f.Status != "" && f.Status != store.DecisionOpen && f.Status != store.DecisionAnswered {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("status must be %s or %s", store.DecisionOpen, store.DecisionAnswered))
		return
	}
	list, err := s.coord.ListDecisions(r.Context(), f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, DecisionListResponse{Decisions: nonNil(list)})
}

func (s *Server) handleAnswerDecision(w http.ResponseWriter, r *http.Request) {
	var body AnswerDecisionRequest
	if !decodeJSON(w, r, &body, false) {
		return
	}
	d, err := s.coord.AnswerDecision(r.Context(), r.PathValue("id"), body.Option)
	if err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusOK, DecisionResponse{Decision: d})
}

func (s *Server) handleResolveSession(w http.ResponseWriter, r *http.Request) {
	var body ResolveSessionRequest
	if !decodeJSON(w, r, &body, false) {
		return
	}
	sess, err := s.coord.ResolveSession(r.Context(), r.PathValue("id"), body.Resolved)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, SessionResponse{Session: sess})
}

func (s *Server) handleForkSession(w http.ResponseWriter, r *http.Request) {
	var body ForkSessionRequest
	if !decodeJSON(w, r, &body, false) {
		return
	}
	sess, ws, err := s.coord.ForkSession(r.Context(), r.PathValue("id"), coordinator.ForkOptions{Title: body.Title, CheckpointID: body.CheckpointID})
	if err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, ForkSessionResponse{Session: sess, Workspace: ws})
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
	writeJSON(w, http.StatusOK, RunListResponse{Runs: nonNil(runs)})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.coord.Store().GetRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RunResponse{Run: run})
}

func (s *Server) handleGetRunEvents(w http.ResponseWriter, r *http.Request) {
	evs, err := s.coord.Store().ListRunEvents(r.Context(), r.PathValue("id"), 0)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, RunEventListResponse{Events: nonNil(evs)})
}

func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	if err := s.coord.CancelRun(r.Context(), r.PathValue("id")); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, CancelRunResponse{Cancelled: true})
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
	writeJSON(w, http.StatusOK, WorkspaceListResponse{Workspaces: nonNil(list)})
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
	writeJSON(w, http.StatusOK, WorkspaceDiffResponse{Workspace: ws.Name, Stat: stat, Patch: patch})
}

func (s *Server) handleWorkspaceHandoff(w http.ResponseWriter, r *http.Request) {
	ws, err := s.coord.Store().GetWorkspace(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var body HandoffRequest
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
	// The coordinator returns the MCP tool's loosely typed result; the HTTP
	// contract is the typed HandoffResponse.
	var out HandoffResponse
	if err := convertJSON(res, &out); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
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
	writeJSON(w, http.StatusOK, CheckpointListResponse{Checkpoints: nonNil(cps)})
}

func (s *Server) handleCreateCheckpoint(w http.ResponseWriter, r *http.Request) {
	ws, err := s.coord.Store().GetWorkspace(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var body CreateCheckpointRequest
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
	writeJSON(w, http.StatusCreated, CheckpointResponse{Checkpoint: cp})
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
	writeJSON(w, http.StatusOK, DiffResponse{Stat: stat, Patch: patch})
}

func (s *Server) handleWorkspaceRollback(w http.ResponseWriter, r *http.Request) {
	ws, err := s.coord.Store().GetWorkspace(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	var body RollbackRequest
	if !decodeJSON(w, r, &body, false) {
		return
	}
	if err := s.coord.RollbackWorkspace(r.Context(), ws.ProjectID, ws.Name, body.CheckpointID); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, RollbackResponse{RolledBack: true})
}

// handleBeginInteractive locks a worktree for a person working in it by hand.
func (s *Server) handleBeginInteractive(w http.ResponseWriter, r *http.Request) {
	lease, err := s.coord.BeginInteractive(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, InteractiveLeaseResponse{Lease: lease})
}

// handleBeginAttach prepares to resume a session's or worker run's
// conversation interactively; end it like an interactive lease.
func (s *Server) handleBeginAttach(w http.ResponseWriter, r *http.Request) {
	lease, err := s.coord.BeginAttach(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, coordinator.ErrSessionBusy) {
			writeErr(w, http.StatusConflict, err)
			return
		}
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, InteractiveLeaseResponse{Lease: lease})
}

// handleEndInteractive checkpoints changes made by hand and releases the lock.
func (s *Server) handleEndInteractive(w http.ResponseWriter, r *http.Request) {
	cp, err := s.coord.EndInteractive(r.Context(), r.PathValue("id"), r.PathValue("lease"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, EndInteractiveResponse{Checkpoint: cp})
}

func (s *Server) handleListMerges(w http.ResponseWriter, r *http.Request) {
	projectID := r.URL.Query().Get("project_id")
	status := r.URL.Query().Get("status")
	merges, err := s.coord.Store().ListPendingMerges(r.Context(), projectID, status)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, MergeListResponse{Merges: nonNil(merges)})
}

func (s *Server) handleApproveMerge(w http.ResponseWriter, r *http.Request) {
	sha, err := s.coord.ApproveMerge(r.Context(), r.PathValue("id"))
	if err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ApproveMergeResponse{Approved: true, CommitSHA: sha})
}

func (s *Server) handleRejectMerge(w http.ResponseWriter, r *http.Request) {
	if err := s.coord.RejectMerge(r.Context(), r.PathValue("id")); err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RejectMergeResponse{Rejected: true})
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
	writeJSON(w, http.StatusOK, MemoryListResponse{Entries: nonNil(entries)})
}

func (s *Server) handlePutMemory(w http.ResponseWriter, r *http.Request) {
	var body PutMemoryRequest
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
	writeJSON(w, http.StatusCreated, MemoryEntryResponse{Entry: entry})
}

func (s *Server) handlePromoteMemory(w http.ResponseWriter, r *http.Request) {
	var body PromoteMemoryRequest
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
	writeJSON(w, http.StatusOK, MemoryEntryResponse{Entry: entry})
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
	writeJSON(w, http.StatusOK, QuotaSummaryResponse{Pools: nonNil(summary), Offload: offload})
}

func (s *Server) handleQuotaProbe(w http.ResponseWriter, r *http.Request) {
	results := s.coord.ProbeQuotas(r.Context())
	summary, err := s.coord.Quota().Summary(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, QuotaProbeResponse{Results: nonNil(results), Pools: nonNil(summary)})
}

func (s *Server) handleQuotaCalibrate(w http.ResponseWriter, r *http.Request) {
	poolID := r.PathValue("pool")
	var body CalibrateQuotaRequest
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
	writeJSON(w, http.StatusOK, CalibrateQuotaResponse{PoolID: poolID, ResetsAt: resetsAt})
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
	writeJSON(w, http.StatusOK, ModelProbeResponse{Meta: meta})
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

// nonNil turns a nil slice into an empty one, so lists encode as [] rather
// than null.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// convertJSON re-decodes a loosely typed value into a typed one.
func convertJSON(src, dst any) error {
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}
