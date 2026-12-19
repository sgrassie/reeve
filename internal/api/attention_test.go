package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestAttentionEndpoint(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "project", t.TempDir(), "main", "claude")
	sess, _ := st.CreateSession(ctx, proj.ID, "test", "claude", "")
	ws, _ := st.CreateWorkspace(ctx, &store.Workspace{ProjectID: proj.ID, Name: "main", Path: t.TempDir(), Branch: "main", IsMain: true})
	if _, err := st.CreateRun(ctx, &store.Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "claude", Role: store.RoleOrchestrator, Status: store.RunFailed}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	srv := NewServer(coordinator.New(cfg, st, nil, events.NewBus(st), qe, models.NewClient(cfg, qe), nil))

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/attention", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var snap attention.Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if got := snap.Sessions[sess.ID]; !got.NeedsAttention || !slices.Equal(got.Reasons, []attention.Reason{attention.RunFailed}) {
		t.Fatalf("session = %+v", got)
	}
	if !snap.Projects[proj.ID].NeedsAttention {
		t.Fatalf("project = %+v", snap.Projects[proj.ID])
	}
}
