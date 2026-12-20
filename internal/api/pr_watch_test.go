package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestPRWatchEndpoints(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "project", t.TempDir(), "main", "claude")
	sess, _ := st.CreateSession(ctx, proj.ID, "Fix login", "claude", "")
	cfg := config.Default()
	qe := quota.NewEngine(st)
	srv := NewServer(coordinator.New(cfg, st, nil, events.NewBus(st), qe, models.NewClient(cfg, qe), nil))
	do := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, status, rec.Body)
		}
		return rec
	}

	do(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/prs", `{"pr":"acme/app#12"}`, http.StatusBadRequest)
	var p ProjectResponse
	_ = json.Unmarshal(do(http.MethodPut, "/api/v1/projects/"+proj.ID+"/pr-watching", `{"enabled":true}`, http.StatusOK).Body.Bytes(), &p)
	if p.Project == nil || !p.Project.WatchPRs {
		t.Fatalf("project = %+v", p.Project)
	}
	do(http.MethodPut, "/api/v1/projects/nope/pr-watching", `{"enabled":true}`, http.StatusNotFound)

	var w PRWatchResponse
	_ = json.Unmarshal(do(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/prs", `{"pr":"https://github.com/acme/app/pull/12"}`, http.StatusCreated).Body.Bytes(), &w)
	if w.Watch == nil || w.Watch.Number != 12 || !w.Watch.Active {
		t.Fatalf("watch = %+v", w.Watch)
	}
	do(http.MethodPost, "/api/v1/sessions/"+sess.ID+"/prs", `{"pr":"not a pr"}`, http.StatusBadRequest)
	do(http.MethodPost, "/api/v1/sessions/nope/prs", `{"pr":"acme/app#1"}`, http.StatusNotFound)

	var list PRWatchListResponse
	_ = json.Unmarshal(do(http.MethodGet, "/api/v1/prs?session_id="+sess.ID, "", http.StatusOK).Body.Bytes(), &list)
	if len(list.Watches) != 1 {
		t.Fatalf("list = %+v", list)
	}
	_ = json.Unmarshal(do(http.MethodPost, "/api/v1/prs/"+w.Watch.ID+"/unwatch", "", http.StatusOK).Body.Bytes(), &w)
	if w.Watch.Active {
		t.Fatalf("still active: %+v", w.Watch)
	}
	_ = json.Unmarshal(do(http.MethodGet, "/api/v1/prs?project_id="+proj.ID+"&active=true", "", http.StatusOK).Body.Bytes(), &list)
	if len(list.Watches) != 0 {
		t.Fatalf("active list = %+v", list)
	}
	do(http.MethodPost, "/api/v1/prs/nope/unwatch", "", http.StatusNotFound)
}
