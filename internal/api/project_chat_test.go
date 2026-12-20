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

func TestProjectChatEndpoints(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "project", t.TempDir(), "main", "claude")
	work, _ := st.CreateSession(ctx, proj.ID, "Fix login", "claude", "")
	cfg := config.Default()
	qe := quota.NewEngine(st)
	srv := NewServer(coordinator.New(cfg, st, nil, events.NewBus(st), qe, models.NewClient(cfg, qe), nil))
	do := func(method, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("")))
		if rec.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, status, rec.Body)
		}
		return rec
	}

	var first, again SessionResponse
	_ = json.Unmarshal(do(http.MethodPost, "/api/v1/projects/"+proj.ID+"/chat", http.StatusOK).Body.Bytes(), &first)
	_ = json.Unmarshal(do(http.MethodPost, "/api/v1/projects/"+proj.ID+"/chat", http.StatusOK).Body.Bytes(), &again)
	if first.Session == nil || first.Session.Kind != store.SessionKindProject || again.Session.ID != first.Session.ID {
		t.Fatalf("chat = %+v then %+v", first.Session, again.Session)
	}
	do(http.MethodPost, "/api/v1/projects/nope/chat", http.StatusNotFound)

	if _, err := st.CreateReport(ctx, &store.SessionReport{SessionID: work.ID, Kind: store.ReportTurnFinished, Summary: "Fixed it."}); err != nil {
		t.Fatal(err)
	}
	var reports ReportListResponse
	_ = json.Unmarshal(do(http.MethodGet, "/api/v1/projects/"+proj.ID+"/reports?limit=10", http.StatusOK).Body.Bytes(), &reports)
	if len(reports.Reports) != 1 || reports.Reports[0].SessionTitle != "Fix login" {
		t.Fatalf("reports = %+v", reports)
	}
	do(http.MethodGet, "/api/v1/projects/"+proj.ID+"/reports?limit=x", http.StatusBadRequest)
}
