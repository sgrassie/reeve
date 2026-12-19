package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

func addProjectTemplate(t *testing.T, repo string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(repo, ".reeve"), 0o755); err != nil {
		t.Fatal(err)
	}
	toml := "[templates.review]\ndescription = \"Review the diff\"\nagent = \"claude\"\nworkspace_mode = \"reuse_worktree\"\nprompt = \"Review the diff for bugs.\"\n"
	if err := os.WriteFile(filepath.Join(repo, ".reeve", "config.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateListShowsProjectTemplates(t *testing.T) {
	f := newFixture(t)
	addProjectTemplate(t, f.repo)

	if err := f.app.Run(context.Background(), []string{"template", "list", "--json"}); err != nil {
		t.Fatal(err)
	}
	var templates []config.NamedTemplate
	if err := json.Unmarshal(f.out.Bytes(), &templates); err != nil {
		t.Fatalf("output: %v\n%s", err, f.out)
	}
	if len(templates) != 1 || templates[0].Name != "review" || templates[0].Agent != "claude" {
		t.Fatalf("templates = %+v", templates)
	}

	f.out.Reset()
	if err := f.app.Run(context.Background(), []string{"template", "list"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "review") || !strings.Contains(f.out.String(), "Review the diff") {
		t.Fatalf("text list = %s", f.out)
	}
}

func TestTemplateRunSendsTheRenderedPrompt(t *testing.T) {
	f := newFixture(t)
	addProjectTemplate(t, f.repo)
	var got string
	f.mock.SetHandler(func(_ context.Context, req adapter.RunRequest, _ func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		got = req.Prompt
		return &adapter.RunResult{FinalOutput: "Reviewed."}, nil
	})

	err := f.app.Run(context.Background(), []string{"template", "run", "review", "--session", f.session.ID, "--worktree", "wt/auth", "--wait", "--json", "Focus", "on", "auth."})
	if err != nil {
		t.Fatal(err)
	}
	var run store.Run
	if err := json.Unmarshal(f.out.Bytes(), &run); err != nil || run.Status != store.RunCompleted {
		t.Fatalf("run = %+v, err %v\n%s", run, err, f.out)
	}
	for _, want := range []string{"Review the diff for bugs.", "Focus on auth.", "workspace_name: wt/auth", "agent: claude"} {
		if !strings.Contains(got, want) {
			t.Fatalf("prompt missing %q:\n%s", want, got)
		}
	}
}

func TestTemplateUsageErrors(t *testing.T) {
	f := newFixture(t)
	for _, args := range [][]string{
		{"template"},
		{"template", "run"},
		{"template", "run", "review"},
		{"template", "bogus"},
		{"template", "list", "stray"},
	} {
		if err := f.app.Run(context.Background(), args); exitCode(err) != ExitUsage {
			t.Errorf("%v: exit %d (err %v), want usage error", args, exitCode(err), err)
		}
	}
}
