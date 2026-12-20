package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestSessionDetailCarriesTheChecklist(t *testing.T) {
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
	get := func() SessionDetailResponse {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+sess.ID, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		var out SessionDetailResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if got := get(); got.Checklist != nil {
		t.Fatalf("checklist before any = %+v", got.Checklist)
	}
	if _, err := st.PutChecklist(ctx, &store.Checklist{SessionID: sess.ID, Title: "Fix", Steps: []store.ChecklistStep{{Text: "a", Status: store.StepActive}}}); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.Checklist == nil || got.Checklist.Title != "Fix" || len(got.Checklist.Steps) != 1 {
		t.Fatalf("checklist = %+v", got.Checklist)
	}
}
