package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestTemplateEndpoints(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".reeve"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".reeve", "config.toml"), []byte("[templates.test-gaps]\nagent = \"codex\"\nprompt = \"Add missing tests.\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proj, _ := st.UpsertProject(ctx, "project", root, "main", "claude")
	cfg := config.Default()
	cfg.Templates = map[string]config.TemplateConfig{
		"codex-review": {Description: "Review", Agent: "codex", SafetyTier: config.SafetyReadOnly, Prompt: "Review the diff."},
	}
	qe := quota.NewEngine(st)
	srv := NewServer(coordinator.New(cfg, st, nil, events.NewBus(st), qe, models.NewClient(cfg, qe), nil))
	do := func(method, path, body string, want int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		if rec.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		return rec.Body.Bytes()
	}

	var list struct {
		Templates []config.NamedTemplate `json:"templates"`
	}
	if err := json.Unmarshal(do(http.MethodGet, "/api/v1/templates?project_id="+proj.ID, "", 200), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Templates) != 2 || list.Templates[0].Name != "codex-review" || list.Templates[1].Name != "test-gaps" {
		t.Fatalf("templates = %+v", list.Templates)
	}
	if err := json.Unmarshal(do(http.MethodGet, "/api/v1/templates", "", 200), &list); err != nil || len(list.Templates) != 1 {
		t.Fatalf("global templates = %+v, err %v", list.Templates, err)
	}

	var rendered struct {
		Prompt string `json:"prompt"`
	}
	body := `{"project_id":"` + proj.ID + `","extra":"Focus on auth.","workspace_name":"wt/auth"}`
	if err := json.Unmarshal(do(http.MethodPost, "/api/v1/templates/codex-review/render", body, 200), &rendered); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered.Prompt, "Review the diff.") || !strings.Contains(rendered.Prompt, "Focus on auth.") || !strings.Contains(rendered.Prompt, "workspace_name: wt/auth") {
		t.Fatalf("rendered = %q", rendered.Prompt)
	}
	do(http.MethodPost, "/api/v1/templates/missing/render", `{}`, 404)
	do(http.MethodGet, "/api/v1/templates?project_id=nope", "", 404)
}
