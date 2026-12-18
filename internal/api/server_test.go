package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestAPIHealthSessionPromptAndQuotaCalibrate(t *testing.T) {
	ctx := context.Background()
	repoDir := t.TempDir()
	cmd := exec.Command("git", "init", "-b", "main")
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, string(out))
	}
	_ = os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hi\n"), 0o644)
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "init"}} {
		c := exec.Command("git", args...)
		c.Dir = repoDir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}

	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	bus := events.NewBus(st)
	gitMgr := gitwt.NewManager(st, cfg.Daemon.WorktreeRoot)
	modelClient := models.NewClient(cfg, qe)
	coord := coordinator.New(cfg, st, gitMgr, bus, qe, modelClient, map[string]adapter.AgentAdapter{
		"claude": adapter.NewMock("claude", "claude-sub", nil),
		"codex":  adapter.NewMock("codex", "codex-sub", nil),
	})
	srv := NewServer(coord)

	// 1. Health endpoint.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Create session.
	createBody, _ := json.Marshal(map[string]any{
		"project_dir":  repoDir,
		"title":        "API Test",
		"orchestrator": "claude",
	})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions", bytes.NewReader(createBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create session expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Session store.Session `json:"session"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	// 3. Send prompt.
	promptBody, _ := json.Marshal(map[string]any{"prompt": "Check status"})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+created.Session.ID+"/prompt", bytes.NewReader(promptBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("send prompt expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Calibrate quota reset timer and verify summary reflects it.
	calBody, _ := json.Marshal(map[string]any{"window_kind": "5h", "resets_in": "3h15m"})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/quota/claude-sub/calibrate", bytes.NewReader(calBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("calibrate expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/quota", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("quota expected 200, got %d", rec.Code)
	}
	var qResp struct {
		Pools   []quota.PoolStatus              `json:"pools"`
		Offload map[string]quota.OffloadSummary `json:"offload"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &qResp)
	for _, window := range []string{"24h", "7d"} {
		got, ok := qResp.Offload[window]
		if !ok || got.PaidGenerated != 50 || got.LocalGenerated != 0 {
			t.Fatalf("offload[%s] = %+v (present %v), want the seeded paid output", window, got, ok)
		}
	}
	found := false
	for _, p := range qResp.Pools {
		if p.Pool.ID == "claude-sub" {
			found = true
			w5 := p.Windows["5h"]
			if w5.Usage.TotalTokens != 150 || w5.ResetsInSec == nil || *w5.ResetsInSec <= 0 {
				t.Fatalf("unexpected claude-sub 5h window: %+v", w5)
			}
		}
	}
	if !found {
		t.Fatalf("claude-sub missing from /api/v1/quota")
	}

	// 5. Embedded Vue 3 Web UI and bootstrap endpoint.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("Reeve")) {
		t.Fatalf("expected embedded Vue index.html, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/bootstrap", nil))
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("default_orchestrator")) {
		t.Fatalf("unexpected bootstrap response %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/does-not-exist", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown API path, got %d", rec.Code)
	}

	// 6. Filesystem browser and add-project endpoint.
	parentDir := filepath.Dir(repoDir)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/fs/browse?path="+parentDir, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("fs/browse expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var browseResp struct {
		Path    string `json:"path"`
		Entries []struct {
			Name      string `json:"name"`
			Path      string `json:"path"`
			IsGitRepo bool   `json:"is_git_repo"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &browseResp); err != nil {
		t.Fatalf("decode browseResp: %v", err)
	}
	foundRepo := false
	for _, e := range browseResp.Entries {
		if e.Name == filepath.Base(repoDir) && e.IsGitRepo {
			foundRepo = true
		}
	}
	if !foundRepo {
		t.Fatalf("expected test git repo in browse entries, got %+v", browseResp.Entries)
	}

	addBody, _ := json.Marshal(map[string]any{"root_path": repoDir})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/projects", bytes.NewReader(addBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/projects expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	repoDir := t.TempDir()
	cmd := exec.Command("git", "init", "-b", "main")
	cmd.Dir = repoDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, string(out))
	}
	_ = os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hi\n"), 0o644)
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "init"}} {
		c := exec.Command("git", args...)
		c.Dir = repoDir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	return repoDir
}

func TestAPIActiveProjectPersistenceAndBootstrap(t *testing.T) {
	ctx := context.Background()
	repoA := initTestRepo(t)
	repoB := initTestRepo(t)

	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	bus := events.NewBus(st)
	gitMgr := gitwt.NewManager(st, cfg.Daemon.WorktreeRoot)
	modelClient := models.NewClient(cfg, qe)
	coord := coordinator.New(cfg, st, gitMgr, bus, qe, modelClient, map[string]adapter.AgentAdapter{
		"claude": adapter.NewMock("claude", "claude-sub", nil),
	})
	srv := NewServer(coord)

	getBootstrap := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/bootstrap", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("bootstrap expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			LastActiveProjectID string `json:"last_active_project_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode bootstrap: %v", err)
		}
		return resp.LastActiveProjectID
	}

	// Initially no active project is set.
	if got := getBootstrap(); got != "" {
		t.Fatalf("expected empty initial last_active_project_id, got %q", got)
	}

	// Add project A -> becomes last active.
	addA, _ := json.Marshal(map[string]any{"root_path": repoA})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/projects", bytes.NewReader(addA)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("add project A expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var resA struct {
		Project store.Project `json:"project"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resA)
	if got := getBootstrap(); got != resA.Project.ID {
		t.Fatalf("expected last_active_project_id %q after adding A, got %q", resA.Project.ID, got)
	}

	// Create session in project B -> project B becomes last active.
	sessBBody, _ := json.Marshal(map[string]any{"project_dir": repoB, "orchestrator": "claude"})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions", bytes.NewReader(sessBBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create session B expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var resB struct {
		Project store.Project `json:"project"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resB)
	if got := getBootstrap(); got != resB.Project.ID {
		t.Fatalf("expected last_active_project_id %q after session in B, got %q", resB.Project.ID, got)
	}

	// Explicitly switch active project back to A via PUT /api/v1/projects/active.
	setBody, _ := json.Marshal(map[string]any{"project_id": resA.Project.ID})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/projects/active", bytes.NewReader(setBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/active expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := getBootstrap(); got != resA.Project.ID {
		t.Fatalf("expected last_active_project_id %q after PUT active, got %q", resA.Project.ID, got)
	}

	// Missing project_id -> 400.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/projects/active", bytes.NewReader([]byte(`{}`))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty project_id, got %d", rec.Code)
	}

	// Unknown project_id -> 404.
	unknownBody, _ := json.Marshal(map[string]any{"project_id": "proj_does_not_exist"})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/projects/active", bytes.NewReader(unknownBody)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown project_id, got %d: %s", rec.Code, rec.Body.String())
	}
}
