package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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

// The generated files are checked in. Run `make schema` (or set
// REEVE_UPDATE_SCHEMA=1) after changing an API type or route.
var goldenFiles = map[string]func() ([]byte, error){
	"../../docs/api/openapi.json": func() ([]byte, error) {
		doc, err := Schema()
		if err != nil {
			return nil, err
		}
		return doc.OpenAPI()
	},
	"../../web/src/api.generated.ts": func() ([]byte, error) {
		doc, err := Schema()
		if err != nil {
			return nil, err
		}
		return []byte(doc.TypeScript()), nil
	},
}

func TestGeneratedSchemaFilesAreUpToDate(t *testing.T) {
	update := os.Getenv("REEVE_UPDATE_SCHEMA") == "1"
	for path, gen := range goldenFiles {
		want, err := gen()
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if update {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v (run `make schema`)", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s is out of date with the Go API types; run `make schema`", path)
		}
	}
}

var pathParam = regexp.MustCompile(`\{[^}]+\}`)

func TestEveryRouteIsRegisteredWithItsPattern(t *testing.T) {
	srv := NewServer(nil)
	for _, r := range Routes() {
		path := pathParam.ReplaceAllString(r.Path, "x")
		req := httptest.NewRequest(r.Method, path, nil)
		_, pattern := srv.mux.Handler(req)
		if want := r.Method + " " + r.Path; pattern != want {
			t.Errorf("%s %s is served by %q, want %q", r.Method, path, pattern, want)
		}
		if r.Summary == "" {
			t.Errorf("%s %s has no summary", r.Method, r.Path)
		}
	}
}

func TestSchemaEndpointServesOpenAPI(t *testing.T) {
	srv := NewServer(nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/schema", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("schema: %d %s", rec.Code, rec.Body.String())
	}
	var spec struct {
		OpenAPI string                    `json:"openapi"`
		Paths   map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.OpenAPI != "3.1.0" {
		t.Fatalf("openapi = %q", spec.OpenAPI)
	}
	for _, r := range Routes() {
		if _, ok := spec.Paths[r.Path][strings.ToLower(r.Method)]; !ok {
			t.Errorf("schema is missing %s %s", r.Method, r.Path)
		}
	}
	// The schema endpoint documents its own JSON body.
	var self struct {
		Responses map[string]struct {
			Content map[string]any `json:"content"`
		} `json:"responses"`
	}
	raw, _ := json.Marshal(spec.Paths["/api/v1/schema"]["get"])
	if err := json.Unmarshal(raw, &self); err != nil {
		t.Fatal(err)
	}
	if _, ok := self.Responses["200"].Content["application/json"]; !ok {
		t.Errorf("GET /api/v1/schema declares no application/json body: %s", raw)
	}
}

func TestSchemaBytesAreBuiltOnce(t *testing.T) {
	a, err := openAPIBytes()
	if err != nil {
		t.Fatal(err)
	}
	b, err := openAPIBytes()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) == 0 || &a[0] != &b[0] {
		t.Fatal("the OpenAPI document should be rendered once and reused")
	}
}

// TestResponsesMatchDeclaredTypes calls the read endpoints of a live server
// and checks each body against its declared response type: no fields the
// type does not declare, and every required top-level field present.
func TestResponsesMatchDeclaredTypes(t *testing.T) {
	ctx := context.Background()
	repo := initTestRepo(t)
	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	coord := coordinator.New(cfg, st, gitwt.NewManager(st, cfg.Daemon.WorktreeRoot), events.NewBus(st), qe, models.NewClient(cfg, qe),
		map[string]adapter.AgentAdapter{"claude": adapter.NewMock("claude", "claude-sub", nil)})
	proj, sess, err := coord.CreateSession(ctx, repo, "contract", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	run, err := coord.SendPrompt(ctx, sess.ID, "hello")
	if err != nil {
		t.Fatal(err)
	}
	wss, err := coord.ListWorkspaces(ctx, proj.ID)
	if err != nil || len(wss) == 0 {
		t.Fatalf("workspaces: %v %d", err, len(wss))
	}
	srv := NewServer(coord).WithDefaultProjectDir(repo)

	byKey := map[string]reflect.Type{}
	for _, r := range Routes() {
		byKey[r.Method+" "+r.Path] = r.Response
	}
	q := "?project_id=" + proj.ID
	cases := []struct{ route, url string }{
		{"GET /api/v1/bootstrap", "/api/v1/bootstrap"},
		{"GET /api/v1/health", "/api/v1/health"},
		{"GET /api/v1/fs/browse", "/api/v1/fs/browse?path=" + repo},
		{"GET /api/v1/projects", "/api/v1/projects"},
		{"GET /api/v1/sessions", "/api/v1/sessions" + q},
		{"GET /api/v1/sessions/{id}", "/api/v1/sessions/" + sess.ID},
		{"GET /api/v1/runs/{id}", "/api/v1/runs/" + run.ID},
		{"GET /api/v1/runs/{id}/events", "/api/v1/runs/" + run.ID + "/events"},
		{"GET /api/v1/workspaces", "/api/v1/workspaces" + q},
		{"GET /api/v1/workspaces/{id}/diff", "/api/v1/workspaces/" + wss[0].ID + "/diff"},
		{"GET /api/v1/workspaces/{id}/checkpoints", "/api/v1/workspaces/" + wss[0].ID + "/checkpoints"},
		{"GET /api/v1/merges", "/api/v1/merges" + q},
		{"GET /api/v1/memory", "/api/v1/memory" + q},
		{"GET /api/v1/quota", "/api/v1/quota"},
	}
	for _, c := range cases {
		t.Run(c.route, func(t *testing.T) {
			typ, ok := byKey[c.route]
			if !ok || typ == nil {
				t.Fatalf("no declared response type for %s", c.route)
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.url, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body.String())
			}
			assertMatchesType(t, rec.Body.Bytes(), typ)
		})
	}
}

func assertMatchesType(t *testing.T, body []byte, typ reflect.Type) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(reflect.New(typ).Interface()); err != nil {
		t.Fatalf("body does not match %s: %v\n%s", typ, err, body)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatal(err)
	}
	for i := range typ.NumField() {
		name, opts, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" || strings.Contains(opts, "omitempty") {
			continue
		}
		if _, ok := top[name]; !ok {
			t.Errorf("%s: required field %q missing from %s", typ, name, body)
		}
	}
}
