package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestResolveSessionEndpoint(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "project", t.TempDir(), "main", "claude")
	sess, _ := st.CreateSession(ctx, proj.ID, "test", "claude", "")
	cfg := config.Default()
	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	srv := NewServer(coordinator.New(cfg, st, nil, events.NewBus(st), qe, models.NewClient(cfg, qe), nil))

	post := func(id, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+id+"/resolve", strings.NewReader(body)))
		return rec
	}

	rec := post(sess.ID, `{"resolved":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp SessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Session.Resolved {
		t.Fatalf("session = %+v", resp.Session)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/attention", nil))
	var snap attention.Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if got := snap.Sessions[sess.ID].State; got != attention.StateResolved {
		t.Fatalf("state = %q", got)
	}

	if rec := post("ses_missing", `{"resolved":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing session status %d", rec.Code)
	}
	if rec := post(sess.ID, `{"resolved":"yes"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body status %d", rec.Code)
	}
}
