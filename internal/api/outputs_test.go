package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestOutputsEndpoints(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	cfg.Daemon.OutputsRoot = t.TempDir()
	qe := quota.NewEngine(st)
	coord := coordinator.New(cfg, st, gitwt.NewManager(st, cfg.Daemon.WorktreeRoot), events.NewBus(st), qe, models.NewClient(cfg, qe),
		map[string]adapter.AgentAdapter{"claude": adapter.NewMock("claude", "claude-sub", nil)})
	proj, _ := st.UpsertProject(ctx, "project", t.TempDir(), "main", "claude")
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
	base := "/api/v1/projects/" + proj.ID + "/outputs"

	html := base64.StdEncoding.EncodeToString([]byte("<script>alert(1)</script>"))
	var put OutputResponse
	_ = json.Unmarshal(do(http.MethodPost, base, `{"path":"report.html","content_base64":"`+html+`"}`, http.StatusCreated).Body.Bytes(), &put)
	if put.Output == nil || put.Output.Path != "report.html" || put.Output.Size != 25 {
		t.Fatalf("upload = %+v", put)
	}
	do(http.MethodPost, base, `{"path":"../x","content_base64":""}`, http.StatusBadRequest)
	do(http.MethodPost, base, `{"path":"x.txt","content_base64":"!!"}`, http.StatusBadRequest)

	var list OutputsResponse
	_ = json.Unmarshal(do(http.MethodGet, base, "", http.StatusOK).Body.Bytes(), &list)
	if len(list.Outputs) != 1 || list.Dir != coord.OutputsDir(proj.ID) || list.MaxFileBytes == 0 {
		t.Fatalf("list = %+v", list)
	}

	// Downloads are attachments that the browser must not sniff or run.
	rec := do(http.MethodGet, base+"/file?path=report.html", "", http.StatusOK)
	if rec.Body.String() != "<script>alert(1)</script>" {
		t.Fatalf("body = %q", rec.Body)
	}
	h := rec.Header()
	if !strings.HasPrefix(h.Get("Content-Disposition"), "attachment;") || h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("download headers = %v", h)
	}
	if !strings.Contains(h.Get("Content-Disposition"), `filename="report.html"`) {
		t.Fatalf("disposition = %q", h.Get("Content-Disposition"))
	}
	do(http.MethodGet, base+"/file?path=missing.txt", "", http.StatusNotFound)
	do(http.MethodGet, base+"/file?path=../../etc/passwd", "", http.StatusBadRequest)

	do(http.MethodDelete, base+"/file?path=report.html", "", http.StatusNoContent)
	do(http.MethodDelete, base+"/file?path=report.html", "", http.StatusNotFound)
	do(http.MethodGet, "/api/v1/projects/proj_missing/outputs", "", http.StatusNotFound)
}
