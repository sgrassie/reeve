package tui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/api"
	"github.com/stuart/reeve/internal/client"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

type apiTransport struct{ h http.Handler }

func (t apiTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func setupTestTUI(t *testing.T) (Model, *store.Store) {
	t.Helper()
	ctx := context.Background()
	repoDir := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	_ = os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# demo\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "init")

	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	cfg.Pools["ws-team"] = config.PoolConfig{
		DisplayName: "Workspace Team",
		Provider:    "google",
		PlanType:    config.PlanSubShared,
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	bus := events.NewBus(st)
	gitMgr := gitwt.NewManager(st, cfg.Daemon.WorktreeRoot)
	modelClient := models.NewClient(cfg, qe)
	coord := coordinator.New(cfg, st, gitMgr, bus, qe, modelClient, map[string]adapter.AgentAdapter{
		"claude": adapter.NewMock("claude", "claude-sub", nil),
		"codex":  adapter.NewMock("codex", "codex-sub", nil),
		"agy":    adapter.NewMock("agy", "agy-sub", nil),
	})
	apiSrv := api.NewServer(coord)
	cl := client.New("http://reeve.local").WithHTTPClient(&http.Client{
		Transport: apiTransport{h: apiSrv},
	})

	proj, sess, err := cl.CreateSession(ctx, repoDir, "TUI Test", "claude", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	m := NewModel(cl, proj, sess)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 130, Height: 36})
	return updated.(Model), st
}

func TestTUIStateFetchQuotaRenderingAndSlashCommands(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()

	// Load initial snapshot via fetchStateCmd.
	msg := m.fetchStateCmd()()
	u, _ := m.Update(msg)
	m = u.(Model)

	// Calibrate claude-sub via slash command.
	u, cmd := m.executeSlashCommand("/quota calibrate claude-sub 2h30m")
	m = u.(Model)
	if cmd == nil {
		t.Fatalf("expected calibrate cmd")
	}
	u, _ = m.Update(cmd())
	m = u.(Model)

	// Reload snapshot and inspect rendered top bar.
	u, _ = m.Update(m.fetchStateCmd()())
	m = u.(Model)
	view := m.View()
	if !strings.Contains(view, "REEVE") || !strings.Contains(view, "orch:claude") {
		t.Fatalf("expected header & orchestrator badge in view")
	}
	if !strings.Contains(view, "claude-sub") || !strings.Contains(view, "↻2h") {
		t.Fatalf("expected claude-sub reset countdown in top bar, got:\n%s", view)
	}
	if !strings.Contains(view, "ws-team 0 (shared)") {
		t.Fatalf("expected shared workspace pool without consumer countdown, got:\n%s", view)
	}

	// Switch orchestrator via /orchestrator codex.
	u, cmd = m.executeSlashCommand("/orchestrator codex")
	m = u.(Model)
	u, _ = m.Update(cmd())
	m = u.(Model)
	if m.session.OrchestratorAgent != "codex" {
		t.Fatalf("expected orchestrator codex, got %q", m.session.OrchestratorAgent)
	}

	// Add canonical memory via /memory put and switch drawer to Memory tab.
	u, cmd = m.executeSlashCommand("/memory put arch/tui decision Bubble Tea console")
	m = u.(Model)
	u, _ = m.Update(cmd())
	m = u.(Model)
	u, _ = m.Update(m.fetchStateCmd()())
	m = u.(Model)

	u, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = u.(Model)
	u, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	m = u.(Model)
	if m.drawerTab != tabMemory || len(m.memory) != 1 {
		t.Fatalf("expected Memory tab with 1 entry, tab=%v len=%d", m.drawerTab, len(m.memory))
	}
	if !strings.Contains(m.View(), "arch/tui") {
		t.Fatalf("expected memory entry rendered in drawer")
	}

	// Stream an SSE text + handoff event into the transcript.
	u, _ = m.Update(sseEventMsg{env: events.Envelope{
		Type:      "run.text",
		RunID:     "run_stream",
		Payload:   adapter.StreamEvent{Kind: "text", Text: "Streaming orchestrator reply"},
		Timestamp: time.Now(),
	}})
	m = u.(Model)
	u, _ = m.Update(sseEventMsg{env: events.Envelope{
		Type:      "run.handoff",
		RunID:     "run_ho",
		Payload:   map[string]any{"workspace": "wt/demo", "to_agent": "codex", "checkpoint_id": "chk_1"},
		Timestamp: time.Now(),
	}})
	m = u.(Model)

	rendered := m.View()
	if !strings.Contains(rendered, "Streaming orchestrator reply") || !strings.Contains(rendered, "Handed off wt/demo -> codex") {
		t.Fatalf("expected SSE text and handoff in transcript:\n%s", rendered)
	}
}

func TestTUIOrchestratorModalSelectsAndClearsModel(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	updated, _ := m.Update(m.fetchStateCmd()())
	m = updated.(Model)

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	updated, _ = m.Update(cmd())
	m = updated.(Model)
	if m.session.OrchestratorModel != "claude-fable-5-2" || !strings.Contains(m.View(), "orch:claude/claude-fable-5-2") {
		t.Fatalf("expected configured suggestion in the session and TUI, got %q", m.session.OrchestratorModel)
	}

	updated, cmd = m.executeSlashCommand("/orchestrator claude")
	m = updated.(Model)
	updated, _ = m.Update(cmd())
	m = updated.(Model)
	if m.session.OrchestratorModel != "" || !strings.Contains(m.View(), "orch:claude/CLI default") {
		t.Fatalf("expected cleared selection to display CLI default, got %q", m.session.OrchestratorModel)
	}
}

func TestTUIAttributesDelegatedOutputToItsRun(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	for _, run := range []struct{ id, agent, role string }{
		{"worker-run", "codex", store.RoleWorker},
		{"model-run", "model:local-llama", store.RoleModelCall},
		{"orchestrator-run", "claude", store.RoleOrchestrator},
	} {
		m.handleSSEEvent(events.Envelope{Type: "run.status", RunID: run.id, Payload: map[string]string{"agent": run.agent, "role": run.role}})
		m.handleSSEEvent(events.Envelope{Type: "run.text", RunID: run.id, Payload: adapter.StreamEvent{Text: "Output from " + run.id}})
	}
	view := m.View()
	for _, label := range []string{"Worker (codex)", "Model call (model:local-llama)", "Orchestrator (claude)"} {
		if !strings.Contains(view, label) {
			t.Fatalf("missing %q in TUI:\n%s", label, view)
		}
	}
}
