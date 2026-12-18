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

func TestSessionRecommendation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, err := st.UpsertProject(ctx, "project", t.TempDir(), "main", "codex")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := st.CreateSession(ctx, proj.ID, "test", "codex", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	qe := quota.NewEngine(st)
	coord := coordinator.New(cfg, st, nil, events.NewBus(st), qe, models.NewClient(cfg, qe), nil)
	srv := NewServer(coord)
	post := func(id, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+id+"/recommend", strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("got %d, want %d: %s", rec.Code, status, rec.Body)
		}
		return rec
	}
	post("missing", `{"prompt":"test"}`, 404)
	post(sess.ID, "{", 400)
	post(sess.ID, `{"prompt":"  "}`, 400)
	var result struct {
		TaskKind   string          `json:"task_kind"`
		Candidates json.RawMessage `json:"candidates"`
	}
	if err := json.Unmarshal(post(sess.ID, `{"prompt":"debug failing tests"}`, 200).Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.TaskKind == "" || len(result.Candidates) == 0 {
		t.Fatalf("incomplete recommendation: %+v", result)
	}
	runs, err := st.ListRunsBySession(ctx, sess.ID)
	if err != nil || len(runs) != 0 {
		t.Fatalf("recommendation dispatched a run: %+v, %v", runs, err)
	}
}
