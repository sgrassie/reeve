package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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

func TestForkSessionEndpoint(t *testing.T) {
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
	qe := quota.NewEngine(st)
	coord := coordinator.New(cfg, st, manager, events.NewBus(st), qe, models.NewClient(cfg, qe), nil)
	proj, _, err := manager.EnsureProject(ctx, repo, "claude")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := st.CreateSession(ctx, proj.ID, "Parent", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := manager.CreateWorktree(ctx, proj, "wt/original")
	if err != nil {
		t.Fatal(err)
	}
	cp, err := manager.Checkpoint(ctx, ws, "", "before")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(coord)
	post := func(path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("POST %s: got %d, want %d: %s", path, rec.Code, status, rec.Body)
		}
		return rec
	}

	var side ForkSessionResponse
	rec := post("/api/v1/sessions/"+sess.ID+"/fork", `{"title":"Side"}`, http.StatusCreated)
	if err := json.Unmarshal(rec.Body.Bytes(), &side); err != nil {
		t.Fatal(err)
	}
	if side.Session == nil || side.Session.ParentSessionID != sess.ID || side.Session.Title != "Side" || side.Workspace != nil {
		t.Fatalf("side quest = %+v", side)
	}

	var fork ForkSessionResponse
	rec = post("/api/v1/sessions/"+sess.ID+"/fork", `{"checkpoint_id":"`+cp.ID+`"}`, http.StatusCreated)
	if err := json.Unmarshal(rec.Body.Bytes(), &fork); err != nil {
		t.Fatal(err)
	}
	if fork.Workspace == nil || fork.Session.ForkCheckpointID != cp.ID || fork.Session.ForkWorkspaceID != fork.Workspace.ID {
		t.Fatalf("fork = %+v", fork)
	}

	post("/api/v1/sessions/nope/fork", `{}`, http.StatusNotFound)
	post("/api/v1/sessions/"+sess.ID+"/fork", `{"checkpoint_id":"nope"}`, http.StatusNotFound)
}
