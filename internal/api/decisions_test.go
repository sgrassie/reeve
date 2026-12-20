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

func TestDecisionEndpoints(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "project", t.TempDir(), "main", "claude")
	sess, _ := st.CreateSession(ctx, proj.ID, "test", "claude", "")
	other, _ := st.CreateSession(ctx, proj.ID, "other", "claude", "")
	mk := func(sessionID string) *store.Decision {
		d, err := st.CreateDecision(ctx, &store.Decision{
			ProjectID: proj.ID, SessionID: sessionID, Role: store.RoleOrchestrator, Question: "Which?",
			Options: []store.DecisionOption{{Label: "A"}, {Label: "B"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := mk(sess.ID)
	mk(other.ID)

	cfg := config.Default()
	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	srv := NewServer(coordinator.New(cfg, st, nil, events.NewBus(st), qe, models.NewClient(cfg, qe), nil))
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}

	rec := do(http.MethodGet, "/api/v1/decisions?session_id="+sess.ID+"&status=open", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status %d: %s", rec.Code, rec.Body)
	}
	var list DecisionListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Decisions) != 1 || list.Decisions[0].ID != d.ID {
		t.Fatalf("decisions = %+v", list.Decisions)
	}
	if rec := do(http.MethodGet, "/api/v1/decisions", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("unscoped list status %d", rec.Code)
	}

	if rec := do(http.MethodPost, "/api/v1/decisions/"+d.ID+"/answer", `{"option":7}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("out-of-range status %d: %s", rec.Code, rec.Body)
	}
	rec = do(http.MethodPost, "/api/v1/decisions/"+d.ID+"/answer", `{"option":1}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("answer status %d: %s", rec.Code, rec.Body)
	}
	var resp DecisionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Decision.Chosen == nil || *resp.Decision.Chosen != 1 {
		t.Fatalf("decision = %+v", resp.Decision)
	}
	if rec := do(http.MethodPost, "/api/v1/decisions/"+d.ID+"/answer", `{"option":0}`); rec.Code != http.StatusConflict {
		t.Fatalf("second answer status %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/v1/decisions/dec_missing/answer", `{"option":0}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing status %d", rec.Code)
	}
}
