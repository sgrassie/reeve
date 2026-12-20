package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestSnoozeAndPauseEndpoints(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	qe := quota.NewEngine(st)
	coord := coordinator.New(cfg, st, gitwt.NewManager(st, cfg.Daemon.WorktreeRoot), events.NewBus(st), qe, models.NewClient(cfg, qe),
		map[string]adapter.AgentAdapter{"claude": adapter.NewMock("claude", "claude-sub", nil)})
	proj, _ := st.UpsertProject(ctx, "project", t.TempDir(), "main", "claude")
	sess, _ := st.CreateSession(ctx, proj.ID, "Fix login", "claude", "")
	srv := NewServer(coord)
	do := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, status, rec.Body)
		}
		return rec
	}

	until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	var s SessionResponse
	_ = json.Unmarshal(do(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/snooze", `{"until":"`+until+`"}`, http.StatusOK).Body.Bytes(), &s)
	if s.Session.SnoozedUntil == nil {
		t.Fatalf("not snoozed: %+v", s.Session)
	}
	s = SessionResponse{}
	_ = json.Unmarshal(do(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/snooze", `{}`, http.StatusOK).Body.Bytes(), &s)
	if s.Session.SnoozedUntil != nil {
		t.Fatalf("not cleared: %+v", s.Session)
	}
	do(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/snooze", `{"until":"yesterday"}`, http.StatusBadRequest)
	do(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/snooze", `{"until":"2000-01-01T00:00:00Z"}`, http.StatusBadRequest)
	do(http.MethodPost, "/api/v1/sessions/nope/snooze", `{"until":"`+until+`"}`, http.StatusNotFound)

	var p ProjectResponse
	_ = json.Unmarshal(do(http.MethodPut, "/api/v1/projects/"+proj.ID+"/pause", `{"paused":true}`, http.StatusOK).Body.Bytes(), &p)
	if !p.Project.Paused {
		t.Fatalf("not paused: %+v", p.Project)
	}
	do(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/prompt", `{"prompt":"hi"}`, http.StatusConflict)
	do(http.MethodPut, "/api/v1/projects/nope/pause", `{"paused":true}`, http.StatusNotFound)
}
