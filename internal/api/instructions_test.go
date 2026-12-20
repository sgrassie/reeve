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

func TestInstructionsEndpoints(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "project", t.TempDir(), "main", "claude")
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
	base := "/api/v1/projects/" + proj.ID + "/instructions"

	var got InstructionsResponse
	_ = json.Unmarshal(do(http.MethodGet, base, "", http.StatusOK).Body.Bytes(), &got)
	if got.Instructions == nil || got.Instructions.Version != 0 || got.MaxBytes != store.MaxInstructionsBytes {
		t.Fatalf("empty = %+v", got)
	}

	_ = json.Unmarshal(do(http.MethodPut, base, `{"body":"Use British English.","base_version":0}`, http.StatusOK).Body.Bytes(), &got)
	if got.Instructions.Version != 1 || got.Instructions.Body != "Use British English." {
		t.Fatalf("after put = %+v", got.Instructions)
	}
	do(http.MethodPut, base, `{"body":"stale","base_version":0}`, http.StatusConflict)
	do(http.MethodPut, base, `{"body":"`+strings.Repeat("x", store.MaxInstructionsBytes+1)+`","base_version":1}`, http.StatusBadRequest)
	do(http.MethodPut, base, `{"body":"Use British English. Small PRs.","base_version":1}`, http.StatusOK)

	_ = json.Unmarshal(do(http.MethodGet, base+"?version=1", "", http.StatusOK).Body.Bytes(), &got)
	if got.Instructions.Version != 1 {
		t.Fatalf("version 1 = %+v", got.Instructions)
	}
	do(http.MethodGet, base+"?version=7", "", http.StatusNotFound)
	do(http.MethodGet, base+"?version=x", "", http.StatusBadRequest)

	var history InstructionVersionsResponse
	_ = json.Unmarshal(do(http.MethodGet, base+"/versions", "", http.StatusOK).Body.Bytes(), &history)
	if len(history.Versions) != 2 || history.Versions[0].Version != 2 {
		t.Fatalf("history = %+v", history)
	}

	do(http.MethodGet, "/api/v1/projects/nope/instructions", "", http.StatusNotFound)
	do(http.MethodPut, "/api/v1/projects/nope/instructions", `{"body":"x"}`, http.StatusNotFound)
}
