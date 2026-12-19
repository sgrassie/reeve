package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func addTUITemplate(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".reeve"), 0o755); err != nil {
		t.Fatal(err)
	}
	toml := "[templates.review]\ndescription = \"Review the diff\"\nagent = \"codex\"\nprompt = \"Review the diff for bugs.\"\n"
	if err := os.WriteFile(filepath.Join(root, ".reeve", "config.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateSlashCommandListsTemplates(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	addTUITemplate(t, m.project.RootPath)

	updated, cmd := m.executeSlashCommand("/template")
	m = runCmd(t, updated.(Model), cmd)
	view := m.View()
	if !strings.Contains(view, "review") || !strings.Contains(view, "Review the diff") {
		t.Fatalf("template list missing:\n%s", view)
	}
}

func TestTemplateSlashCommandSendsRenderedPrompt(t *testing.T) {
	m, st := setupTestTUI(t)
	defer m.cancel()
	addTUITemplate(t, m.project.RootPath)

	updated, cmd := m.executeSlashCommand("/template review Focus on auth.")
	m = updated.(Model)
	// Rendering returns a message whose handling sends the prompt.
	updated, send := m.Update(cmd())
	m = runCmd(t, updated.(Model), send)

	runs, err := st.ListRunsBySession(context.Background(), m.session.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %+v, err %v", runs, err)
	}
	for _, want := range []string{"Review the diff for bugs.", "Focus on auth.", "agent: codex"} {
		if !strings.Contains(runs[0].Prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, runs[0].Prompt)
		}
	}

	updated, cmd = m.executeSlashCommand("/template nope")
	m = runCmd(t, updated.(Model), cmd)
	if !strings.Contains(m.View(), "nope") {
		t.Fatalf("unknown template should report an error:\n%s", m.View())
	}
}
