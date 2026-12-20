package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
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
	cfg.Daemon.OutputsRoot = t.TempDir()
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

// runCmd executes cmd (flattening batches, skipping spinner ticks) and feeds
// each resulting message back into the model. Follow-up commands are ignored.
func runCmd(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			m = runCmd(t, m, c)
		}
	case spinner.TickMsg, nil:
	default:
		u, _ := m.Update(msg)
		m = u.(Model)
	}
	return m
}

func key(t *testing.T, m Model, k tea.KeyMsg) (Model, tea.Cmd) {
	t.Helper()
	u, cmd := m.Update(k)
	return u.(Model), cmd
}

func runeKey(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }

func TestTUIDestructiveDrawerActionsNeedConfirmation(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()

	m.merges = []*store.PendingMerge{{ID: "pm_missing", Strategy: "squash"}}
	m, _ = key(t, m, tea.KeyMsg{Type: tea.KeyTab})
	if m.focus != focusDrawer {
		t.Fatalf("expected drawer focus")
	}

	// First press only arms the confirmation.
	m, cmd := key(t, m, runeKey('x'))
	if cmd != nil || m.confirm == nil {
		t.Fatalf("expected pending confirmation and no command, confirm=%v cmd=%v", m.confirm, cmd != nil)
	}
	if !strings.Contains(m.View(), "Reject merge pm_missing?") {
		t.Fatalf("expected confirmation prompt in footer:\n%s", m.View())
	}

	// Any other key cancels.
	m, cmd = key(t, m, runeKey('n'))
	if cmd != nil || m.confirm != nil || m.statusMsg != "Cancelled." {
		t.Fatalf("expected cancellation, confirm=%v status=%q", m.confirm, m.statusMsg)
	}

	// Approve also needs confirming; y executes it as a tracked operation.
	m, _ = key(t, m, runeKey('a'))
	if m.confirm == nil || !strings.Contains(m.confirm.prompt, "Approve merge pm_missing") {
		t.Fatalf("expected approve confirmation, got %+v", m.confirm)
	}
	m, cmd = key(t, m, runeKey('y'))
	if cmd == nil || m.pendingOps != 1 || m.confirm != nil {
		t.Fatalf("expected confirmed op in flight, pendingOps=%d", m.pendingOps)
	}
	if !strings.Contains(m.View(), "Working: approve merge pm_missing") {
		t.Fatalf("expected pending-op indicator:\n%s", m.View())
	}
	// The merge does not exist, so the daemon errors; the counter must still drain.
	m = runCmd(t, m, cmd)
	if m.pendingOps != 0 || m.lastErr == "" {
		t.Fatalf("expected op drained with error, pendingOps=%d err=%q", m.pendingOps, m.lastErr)
	}

	// Memory archive is guarded too.
	m.memory = []*store.MemoryEntry{{ID: "mem_1", TopicKey: "arch/x", Kind: "decision", Status: store.MemoryStatusDraft}}
	m, _ = key(t, m, runeKey('2'))
	m, cmd = key(t, m, runeKey('x'))
	if cmd != nil || m.confirm == nil || !strings.Contains(m.confirm.prompt, "Archive memory entry arch/x") {
		t.Fatalf("expected archive confirmation, got %+v", m.confirm)
	}
}

func TestTUIQuitGuardWhileBusy(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()

	m.busy = true
	m, cmd := key(t, m, tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd != nil || !m.quitArmed {
		t.Fatalf("expected first Ctrl+C to arm quit guard")
	}
	if !strings.Contains(m.View(), "press Ctrl+C or Ctrl+Q again") && !strings.Contains(m.View(), "Press Ctrl+C or Ctrl+Q again") {
		t.Fatalf("expected quit warning in footer:\n%s", m.View())
	}
	// Another key disarms it.
	m, _ = key(t, m, runeKey('a'))
	if m.quitArmed {
		t.Fatalf("expected other key to disarm quit guard")
	}
	m, _ = key(t, m, tea.KeyMsg{Type: tea.KeyCtrlQ})
	_, cmd = key(t, m, tea.KeyMsg{Type: tea.KeyCtrlQ})
	if cmd == nil {
		t.Fatalf("expected second quit press to quit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg")
	}

	idle, _ := setupTestTUI(t)
	defer idle.cancel()
	_, cmd = key(t, idle, tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil {
		t.Fatalf("expected immediate quit when idle")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg when idle")
	}
}

func TestTUICancelInFlightRun(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()

	m.busy = true
	m, cmd := key(t, m, tea.KeyMsg{Type: tea.KeyCtrlX})
	if cmd != nil || !strings.Contains(m.statusMsg, "not started yet") {
		t.Fatalf("expected feedback when run id unknown, status=%q", m.statusMsg)
	}

	u, _ := m.Update(sseEventMsg{env: events.Envelope{
		Type:    "run.status",
		RunID:   "run_live",
		Payload: map[string]any{"status": store.RunRunning, "role": store.RoleOrchestrator},
	}})
	m = u.(Model)
	if m.currentRunID != "run_live" {
		t.Fatalf("expected current run id tracked, got %q", m.currentRunID)
	}
	m, cmd = key(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if cmd == nil || m.pendingOps != 1 || !strings.Contains(m.pendingLabel, "run_live") {
		t.Fatalf("expected cancel op in flight, pendingOps=%d label=%q", m.pendingOps, m.pendingLabel)
	}

	u, _ = m.Update(promptDoneMsg{})
	m = u.(Model)
	if m.busy || m.currentRunID != "" {
		t.Fatalf("expected run tracking cleared on completion")
	}
}

func TestTUIFocusSkipsHiddenDrawer(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()

	u, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m = u.(Model)
	m, _ = key(t, m, tea.KeyMsg{Type: tea.KeyTab})
	if m.focus != focusPrompt {
		t.Fatalf("expected Tab to skip hidden drawer")
	}

	u, _ = m.Update(tea.WindowSizeMsg{Width: 130, Height: 30})
	m = u.(Model)
	m, _ = key(t, m, tea.KeyMsg{Type: tea.KeyTab})
	if m.focus != focusDrawer {
		t.Fatalf("expected Tab to focus visible drawer")
	}
	u, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m = u.(Model)
	if m.focus != focusPrompt || !m.promptInput.Focused() {
		t.Fatalf("expected focus to return to prompt when drawer is hidden by shrinking")
	}
}

func TestTUIPollErrorClearsAndHintsStayVisible(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()

	u, _ := m.Update(stateSnapshotMsg{err: context.DeadlineExceeded})
	m = u.(Model)
	view := m.View()
	if !strings.Contains(view, "daemon poll failed") || !strings.Contains(view, "Ctrl+Q quit") {
		t.Fatalf("expected error and hints together:\n%s", view)
	}
	u, _ = m.Update(m.fetchStateCmd()())
	m = u.(Model)
	if m.lastErr != "" {
		t.Fatalf("expected poll error cleared after successful poll, got %q", m.lastErr)
	}
}

func TestTUILayoutFitsAndDrawerScrolls(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()

	for i := 0; i < 40; i++ {
		m.memory = append(m.memory, &store.MemoryEntry{
			ID: "mem", TopicKey: "topic/" + string(rune('a'+i%26)), Kind: "fact",
			Status: store.MemoryStatusCanonical, AuthorAgent: "claude", Content: "日本語の内容",
		})
	}
	m, _ = key(t, m, tea.KeyMsg{Type: tea.KeyTab})
	m, _ = key(t, m, runeKey('2'))

	view := m.View()
	if got := lipgloss.Height(view); got > m.height {
		t.Fatalf("view height %d exceeds terminal height %d", got, m.height)
	}
	if got := lipgloss.Width(view); got > m.width {
		t.Fatalf("view width %d exceeds terminal width %d", got, m.width)
	}
	if !strings.Contains(view, "↓") || strings.Contains(view, "↑ ") {
		t.Fatalf("expected only a down scroll indicator at the top:\n%s", view)
	}

	for i := 0; i < 39; i++ {
		m, _ = key(t, m, runeKey('j'))
	}
	view = m.View()
	if !strings.Contains(view, "↑") || !strings.Contains(view, "▸ [canon/fact] topic/n") {
		t.Fatalf("expected window to follow selection to the last entry:\n%s", view)
	}
}

func TestTruncateAndWrapAreRuneSafe(t *testing.T) {
	inputs := []string{"héllo wörld ünïcödé strings", "日本語のテキストを切り詰める", "emoji 🎉🎉🎉🎉🎉 party"}
	for _, in := range inputs {
		for w := 4; w < 20; w++ {
			out := truncateLine(in, w)
			if !utf8.ValidString(out) {
				t.Fatalf("truncateLine(%q, %d) produced invalid UTF-8: %q", in, w, out)
			}
			if lipgloss.Width(out) > w {
				t.Fatalf("truncateLine(%q, %d) width %d", in, w, lipgloss.Width(out))
			}
		}
		wrapped := wrapText(in+" "+in, 12)
		if !utf8.ValidString(wrapped) {
			t.Fatalf("wrapText produced invalid UTF-8: %q", wrapped)
		}
		for _, line := range strings.Split(wrapped, "\n") {
			if lipgloss.Width(line) > 12 {
				t.Fatalf("wrapText line %q exceeds width", line)
			}
		}
	}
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
	m = runCmd(t, m, cmd)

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
	m = runCmd(t, m, cmd)
	if m.session.OrchestratorAgent != "codex" {
		t.Fatalf("expected orchestrator codex, got %q", m.session.OrchestratorAgent)
	}

	// Add canonical memory via /memory put and switch drawer to Memory tab.
	u, cmd = m.executeSlashCommand("/memory put arch/tui decision Bubble Tea console")
	m = u.(Model)
	m = runCmd(t, m, cmd)
	if m.pendingOps != 0 {
		t.Fatalf("expected pending ops to drain, got %d", m.pendingOps)
	}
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
	m = runCmd(t, updated.(Model), cmd)
	if m.session.OrchestratorModel != "claude-fable-5-2" || !strings.Contains(m.View(), "orch:claude/claude-fable-5-2") {
		t.Fatalf("expected configured suggestion in the session and TUI, got %q", m.session.OrchestratorModel)
	}

	updated, cmd = m.executeSlashCommand("/orchestrator claude")
	m = runCmd(t, updated.(Model), cmd)
	if m.session.OrchestratorModel != "" || !strings.Contains(m.View(), "orch:claude/CLI default") {
		t.Fatalf("expected cleared selection to display CLI default, got %q", m.session.OrchestratorModel)
	}
}

func TestTUIOrchestratorModelSuggestionsScrollAndFilter(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	updated, _ := m.Update(m.fetchStateCmd()())
	m = updated.(Model)
	if len(m.agents) == 0 {
		t.Fatalf("expected agent health in state")
	}
	choices := make([]string, 0, 10)
	for i := 1; i <= 10; i++ {
		choices = append(choices, fmt.Sprintf("claude-discovered-%02d", i))
	}
	for i := range m.agents {
		if m.agents[i].AgentID == "claude" {
			m.agents[i].ModelChoices = choices
		}
	}

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)

	view := m.View()
	if !strings.Contains(view, "claude-discovered-01") || !strings.Contains(view, "claude-discovered-06") {
		t.Fatalf("expected first window of suggestions:\n%s", view)
	}
	if strings.Contains(view, "claude-discovered-07") || !strings.Contains(view, "1–6 of 10") {
		t.Fatalf("expected suggestions to be windowed at six rows:\n%s", view)
	}

	for i := 0; i < 7; i++ {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
		m = updated.(Model)
	}
	view = m.View()
	if !strings.Contains(view, "claude-discovered-07") || strings.Contains(view, "claude-discovered-01") || !strings.Contains(view, "2–7 of 10") {
		t.Fatalf("expected Down to scroll the suggestion window:\n%s", view)
	}

	m = typeOrchestratorModel(m, "03")
	view = m.View()
	if !strings.Contains(view, "claude-discovered-03") || !strings.Contains(view, "1 of 10 models match") {
		t.Fatalf("expected filter to narrow suggestions:\n%s", view)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.orchestratorModelInput.Value() != "claude-discovered-03" {
		t.Fatalf("expected filtered suggestion to be selected, got %q", m.orchestratorModelInput.Value())
	}

	m = typeOrchestratorModel(m, "no-such-model")
	if view := m.View(); !strings.Contains(view, "No matching models") {
		t.Fatalf("expected empty-filter hint:\n%s", view)
	}

	m.orchestratorModelInput.SetValue("claude-discovered-03")
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = runCmd(t, updated.(Model), cmd)
	if m.session.OrchestratorModel != "claude-discovered-03" {
		t.Fatalf("expected discovered model to be applied, got %q", m.session.OrchestratorModel)
	}
}

// typeOrchestratorModel clears the model field and types text into it, as a user would.
func typeOrchestratorModel(m Model, text string) Model {
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlU})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)})
	return updated.(Model)
}

func TestTUIOrchestratorModelFilterSurvivesArrowAndTab(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	updated, _ := m.Update(m.fetchStateCmd()())
	m = updated.(Model)
	for i := range m.agents {
		if m.agents[i].AgentID == "claude" {
			m.agents[i].ModelChoices = []string{"gpt-a", "other-b", "gpt-c", "gpt-d"}
		}
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	m = typeOrchestratorModel(m, "gpt")

	press := func(k tea.KeyType, want string) {
		t.Helper()
		updated, _ := m.Update(tea.KeyMsg{Type: k})
		m = updated.(Model)
		if got := m.orchestratorModelInput.Value(); got != want {
			t.Fatalf("after %v: model = %q, want %q", k, got, want)
		}
		view := m.View()
		if strings.Contains(view, "other-b") || !strings.Contains(view, "3 of 4 models match") {
			t.Fatalf("after %v: expected the gpt filter to stay applied:\n%s", k, view)
		}
	}
	press(tea.KeyDown, "gpt-a")
	press(tea.KeyDown, "gpt-c")
	press(tea.KeyDown, "gpt-d")
	press(tea.KeyUp, "gpt-c")
	press(tea.KeyTab, "gpt-d")
	press(tea.KeyTab, "") // past the last match, Tab returns to the CLI default
	press(tea.KeyTab, "gpt-a")

	// Typing again replaces the filter.
	m = typeOrchestratorModel(m, "other")
	if view := m.View(); !strings.Contains(view, "1 of 4 models match") {
		t.Fatalf("expected a new filter after typing:\n%s", view)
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

func TestTUIShowsTheModelADelegatedRunUses(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	m.handleSSEEvent(events.Envelope{Type: "run.status", RunID: "chosen", Payload: map[string]string{"agent": "codex", "role": store.RoleWorker, "model": "gpt-6.3-astra"}})
	m.handleSSEEvent(events.Envelope{Type: "run.text", RunID: "chosen", Payload: adapter.StreamEvent{Text: "Chosen output"}})
	m.handleSSEEvent(events.Envelope{Type: "run.status", RunID: "reported", Payload: map[string]string{"agent": "claude", "role": store.RoleWorker}})
	m.handleSSEEvent(events.Envelope{Type: "run.model", RunID: "reported", Payload: adapter.StreamEvent{Kind: "model", Model: "claude-sonnet-5-5"}})
	m.handleSSEEvent(events.Envelope{Type: "run.text", RunID: "reported", Payload: adapter.StreamEvent{Text: "Reported output"}})
	// A later status without a model must not erase the reported one.
	m.handleSSEEvent(events.Envelope{Type: "run.status", RunID: "reported", Payload: map[string]string{"agent": "claude", "role": store.RoleWorker, "status": "completed"}})

	view := m.View()
	for _, label := range []string{"Worker (codex · gpt-6.3-astra)", "Worker (claude · claude-sonnet-5-5)"} {
		if !strings.Contains(view, label) {
			t.Fatalf("missing %q in TUI:\n%s", label, view)
		}
	}
}

// Finishing an orchestrator turn must not erase the model a run.model or
// run.status event reported for it.
func TestTUIKeepsTheModelWhenATurnFinishes(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	m.handleSSEEvent(events.Envelope{Type: "run.status", RunID: "turn", Payload: map[string]string{"agent": "claude", "role": store.RoleOrchestrator}})
	m.handleSSEEvent(events.Envelope{Type: "run.model", RunID: "turn", Payload: adapter.StreamEvent{Kind: "model", Model: "claude-opus-5-5"}})
	u, _ := m.Update(promptDoneMsg{run: &store.Run{ID: "turn", AgentID: "claude", Role: store.RoleOrchestrator, FinalOutput: "Done"}})
	m = u.(Model)
	if got := m.runLabels["turn"].Model; got != "claude-opus-5-5" {
		t.Fatalf("model after the turn finished = %q", got)
	}
	u, _ = m.Update(promptDoneMsg{run: &store.Run{ID: "turn2", AgentID: "claude", Model: "claude-sonnet-5-5", Role: store.RoleOrchestrator, FinalOutput: "Done"}})
	m = u.(Model)
	if got := m.runLabels["turn2"].Model; got != "claude-sonnet-5-5" {
		t.Fatalf("model from the finished run = %q", got)
	}
}
