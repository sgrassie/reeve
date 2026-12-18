package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestCheckpointHistoryAndComparison(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"commit", "--allow-empty", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	manager := gitwt.NewManager(st, cfg.Daemon.WorktreeRoot)
	proj, ws, err := manager.EnsureProject(ctx, repo, "claude")
	if err != nil {
		t.Fatal(err)
	}
	other, err := manager.CreateWorktree(ctx, proj, "other")
	if err != nil {
		t.Fatal(err)
	}
	first, err := manager.Checkpoint(ctx, ws, "", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	second, err := manager.Checkpoint(ctx, ws, "", "second")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := manager.Checkpoint(ctx, other, "", "other")
	if err != nil {
		t.Fatal(err)
	}
	qe := quota.NewEngine(st)
	coord := coordinator.New(cfg, st, manager, events.NewBus(st), qe, models.NewClient(cfg, qe), nil)
	srv := NewServer(coord)
	get := func(path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != status {
			t.Fatalf("GET %s: got %d, want %d: %s", path, rec.Code, status, rec.Body)
		}
		return rec
	}
	base := "/api/v1/workspaces/" + ws.ID + "/checkpoints"
	var history struct {
		Checkpoints []store.Checkpoint `json:"checkpoints"`
	}
	if err := json.Unmarshal(get(base, 200).Body.Bytes(), &history); err != nil || len(history.Checkpoints) != 2 {
		t.Fatalf("history: %+v, %v", history, err)
	}
	diff := get(base+"/diff?from="+first.ID+"&to="+second.ID, 200)
	if !strings.Contains(diff.Body.String(), "+hello") {
		t.Fatalf("missing patch: %s", diff.Body)
	}
	get(base+"/diff?from="+first.ID, 200)
	get(base+"/diff", 400)
	get(base+"/diff?from=missing", 404)
	get(base+"/diff?from="+foreign.ID, 404)
	get(base+"/diff?from="+first.ID+"&to="+foreign.ID, 404)
	get("/api/v1/workspaces/missing/checkpoints", 404)
	post := func(body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, base, strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("POST checkpoint: got %d, want %d: %s", rec.Code, status, rec.Body)
		}
		return rec
	}
	post(`{"summary":"manual snapshot"}`, 201)
	post("{", 400)
	if err := st.AcquireWorkspaceLock(ctx, ws.ID, "active-run"); err != nil {
		t.Fatal(err)
	}
	post(`{"summary":"busy"}`, 409)
	if err := st.ReleaseWorkspaceLock(ctx, ws.ID, "active-run"); err != nil {
		t.Fatal(err)
	}
}
