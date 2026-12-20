package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/client"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

type focusArea int

const (
	focusPrompt focusArea = iota
	focusDrawer
)

type drawerTab int

const (
	tabWorktrees drawerTab = iota
	tabMemory
	tabQuotas
)

type modalKind int

const (
	modalNone modalKind = iota
	modalOrchestrator
	modalHandoff
	modalAttention
)

type transcriptItem struct {
	RunID   string
	Role    string // user | assistant | tool | handoff | system | error
	Text    string
	Created time.Time
}

type runIdentity struct {
	Agent string `json:"agent"`
	Role  string `json:"role"`
	Model string `json:"model"`
}

// describe names the agent and, when known, the model a run uses.
func (id runIdentity) describe() string {
	if id.Model == "" {
		return sanitizeText(id.Agent, false)
	}
	return sanitizeText(id.Agent, false) + " · " + sanitizeText(id.Model, false)
}

// --- Bubble Tea Messages ---

type stateSnapshotMsg struct {
	agents     []adapter.HealthStatus
	models     []models.ModelInfo
	quotas     []quota.PoolStatus
	workspaces []*store.Workspace
	merges     []*store.PendingMerge
	memory     []*store.MemoryEntry
	decisions  []*store.Decision
	checklist  *store.Checklist
	err        error
}

type sseConnectedMsg struct {
	ch <-chan events.Envelope
}

type sseEventMsg struct {
	env events.Envelope
}

type sseClosedMsg struct {
	err error
}

type promptDoneMsg struct {
	run *store.Run
	err error
}

type actionResultMsg struct {
	notice  string
	err     error
	session *store.Session
	diff    string
	refresh bool
	// op marks results of commands started via startOp, so the pending-ops
	// counter can be decremented when they complete (success or error).
	op bool
}

// confirmAction is a destructive drawer action awaiting a "y" keypress.
type confirmAction struct {
	prompt string  // shown in the status line
	label  string  // pending-op label once confirmed
	cmd    tea.Cmd // executed on confirmation
}

type tickMsg time.Time

// --- Model ---

type Model struct {
	ctx    context.Context
	cancel context.CancelFunc
	cl     *client.Client

	project *store.Project
	session *store.Session

	width  int
	height int

	focus      focusArea
	showDrawer bool
	drawerTab  drawerTab
	selected   int

	modal                        modalKind
	modalChoices                 []string
	modalChoiceIdx               int
	orchestratorEditingModel     bool
	orchestratorModelInput       textinput.Model
	orchestratorSuggestionOffset int
	// orchestratorModelFilter is the text the user typed. It narrows the
	// suggestions and stays applied while arrows and Tab change the selection.
	orchestratorModelFilter string
	handoffWS                    *store.Workspace
	handoffInput                 textinput.Model
	handoffSelecting             bool // true = picking agent, false = typing instruction

	promptInput textinput.Model
	viewport    viewport.Model
	spinner     spinner.Model
	busy        bool
	statusMsg   string
	lastErr     string
	pollErr     bool // lastErr originated from a background state poll

	// currentRunID is the orchestrator run started by the in-flight prompt,
	// learnt from the run.status SSE event (SendPrompt blocks until done).
	currentRunID string

	// pendingOps counts in-flight daemon actions (diff, handoff, merge,
	// memory, orchestrator switch); pendingLabel describes the latest one.
	pendingOps   int
	pendingLabel string

	confirm   *confirmAction
	quitArmed bool

	transcript []transcriptItem
	runLabels  map[string]runIdentity
	agents     []adapter.HealthStatus
	models     []models.ModelInfo
	quotas     []quota.PoolStatus
	workspaces []*store.Workspace
	merges     []*store.PendingMerge
	memory     []*store.MemoryEntry

	sseCh      <-chan events.Envelope
	sseBackoff time.Duration

	attention     attention.Snapshot
	haveAttention bool
	sessionTitles map[string]string
	// decisions are this session's open decisions, oldest first.
	decisions      []*store.Decision
	shownDecisions map[string]bool
	// checklist is the orchestrator's latest progress checklist, if any.
	checklist  *store.Checklist
	notifyMode string
	notifyOut  io.Writer
}

func NewModel(cl *client.Client, proj *store.Project, sess *store.Session) Model {
	ctx, cancel := context.WithCancel(context.Background())

	ti := textinput.New()
	ti.Prompt = ""
	ti.Placeholder = "Prompt orchestrator or type /help..."
	ti.Focus()
	ti.CharLimit = 8192

	hi := textinput.New()
	hi.Prompt = ""
	hi.Placeholder = "Handoff instructions for incoming agent..."
	hi.CharLimit = 2048

	mi := textinput.New()
	mi.Prompt = ""
	mi.Width = 40

	sp := spinner.New()
	sp.Spinner = spinner.Dot

	vp := viewport.New(80, 20)

	m := Model{
		ctx:                    ctx,
		cancel:                 cancel,
		cl:                     cl,
		project:                proj,
		session:                sess,
		width:                  120,
		height:                 34,
		focus:                  focusPrompt,
		showDrawer:             true,
		drawerTab:              tabWorktrees,
		promptInput:            ti,
		handoffInput:           hi,
		orchestratorModelInput: mi,
		viewport:               vp,
		spinner:                sp,
		runLabels:              make(map[string]runIdentity),
		transcript: []transcriptItem{
			{
				Role:    "system",
				Text:    fmt.Sprintf("Connected to %s (orchestrator: %s). Press Ctrl+O to switch orchestrator, Ctrl+B to toggle drawer, Ctrl+G for sessions needing attention, or type /help.", proj.Name, sess.OrchestratorAgent),
				Created: time.Now(),
			},
		},
	}
	m.rebuildViewport()
	return m
}

func (m Model) Init() tea.Cmd {
	return tea.Batch(
		textinput.Blink,
		m.spinner.Tick,
		m.fetchStateCmd(),
		m.fetchAttentionCmd(),
		m.connectSSECmd(),
		tickCmd(),
	)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		if m.focus == focusDrawer && !m.drawerVisible() {
			m.focus = focusPrompt
			m.promptInput.Focus()
		}
		m.resizeLayout()
		m.rebuildViewport()
		return m, nil

	case spinner.TickMsg:
		if m.spinning() {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)

	case tickMsg:
		cmds = append(cmds, tickCmd(), m.fetchStateCmd())
		return m, tea.Batch(cmds...)

	case stateSnapshotMsg:
		if msg.err != nil {
			m.lastErr = "daemon poll failed: " + msg.err.Error()
			m.pollErr = true
		} else {
			if m.pollErr {
				m.lastErr = ""
				m.pollErr = false
			}
			m.agents = msg.agents
			m.models = msg.models
			m.quotas = msg.quotas
			m.workspaces = msg.workspaces
			m.merges = msg.merges
			m.memory = msg.memory
			m.applyDecisions(msg.decisions)
			m.checklist = msg.checklist
			m.clampSelection()
		}
		return m, nil

	case sseConnectedMsg:
		m.sseCh = msg.ch
		m.sseBackoff = 0
		return m, waitSSECmd(m.sseCh)

	case attentionMsg:
		if msg.err == nil {
			m.sessionTitles = msg.titles
			m.applyAttention(msg.snap)
		}
		return m, nil

	case sseEventMsg:
		m.handleSSEEvent(msg.env)
		cmds = append(cmds, waitSSECmd(m.sseCh))
		if msg.env.Type == "attention.changed" && m.missingAttentionTitles() {
			cmds = append(cmds, m.fetchAttentionCmd())
		}
		if msg.env.Type == "quota.updated" || msg.env.Type == "merge.pending" || msg.env.Type == "workspace.merged" ||
			strings.HasPrefix(msg.env.Type, "decision.") || msg.env.Type == "checklist.updated" {
			cmds = append(cmds, m.fetchStateCmd())
		}
		return m, tea.Batch(cmds...)

	case sseClosedMsg:
		m.sseCh = nil
		if msg.err != nil {
			m.lastErr = "event stream disconnected: " + msg.err.Error()
			m.pollErr = true
		}
		// Reconnect with capped exponential backoff while the TUI is running.
		if m.ctx.Err() == nil {
			delay := m.sseBackoff
			if delay <= 0 {
				delay = time.Second
			} else {
				delay = min(delay*2, 30*time.Second)
			}
			m.sseBackoff = delay
			return m, tea.Tick(delay, func(time.Time) tea.Msg {
				ch, err := m.cl.StreamEvents(m.ctx, m.session.ID)
				if err != nil {
					return sseClosedMsg{err: err}
				}
				return sseConnectedMsg{ch: ch}
			})
		}
		return m, nil

	case promptDoneMsg:
		m.busy = false
		m.currentRunID = ""
		m.quitArmed = false
		if msg.err != nil {
			m.setErr(msg.err.Error())
			m.appendTranscript(transcriptItem{
				Role:    "error",
				Text:    msg.err.Error(),
				Created: time.Now(),
			})
		} else if msg.run != nil && msg.run.FinalOutput != "" {
			identity := runIdentity{Agent: msg.run.AgentID, Role: msg.run.Role, Model: msg.run.Model}
			if identity.Model == "" {
				identity.Model = m.runLabels[msg.run.ID].Model
			}
			m.labelRun(msg.run.ID, identity)
			// If SSE didn't already stream text for this run, append the final output.
			if !m.hasRunText(msg.run.ID) {
				m.appendTranscript(transcriptItem{
					RunID:   msg.run.ID,
					Role:    "assistant",
					Text:    msg.run.FinalOutput,
					Created: time.Now(),
				})
			}
		}
		return m, m.fetchStateCmd()

	case templateRenderedMsg:
		if msg.err != nil {
			m.setErr(msg.err.Error())
			m.appendTranscript(transcriptItem{Role: "error", Text: msg.err.Error(), Created: time.Now()})
			return m, nil
		}
		if m.busy {
			m.statusMsg = "Orchestrator is still running..."
			return m, nil
		}
		return m.startPrompt(msg.prompt)

	case actionResultMsg:
		if msg.op && m.pendingOps > 0 {
			m.pendingOps--
			if m.pendingOps == 0 {
				m.pendingLabel = ""
			}
		}
		if msg.err != nil {
			m.setErr(msg.err.Error())
			m.appendTranscript(transcriptItem{Role: "error", Text: msg.err.Error(), Created: time.Now()})
		} else {
			m.lastErr = ""
			m.pollErr = false
			if msg.session != nil {
				m.session = msg.session
			}
			if msg.notice != "" {
				m.statusMsg = msg.notice
				m.appendTranscript(transcriptItem{Role: "system", Text: msg.notice, Created: time.Now()})
			}
			if msg.diff != "" {
				m.appendTranscript(transcriptItem{Role: "system", Text: msg.diff, Created: time.Now()})
			}
		}
		if msg.refresh {
			return m, m.fetchStateCmd()
		}
		return m, nil

	case tea.KeyMsg:
		return m.handleKey(msg)
	}

	return m, nil
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if key == "ctrl+c" || key == "ctrl+q" {
		if m.busy && !m.quitArmed {
			m.quitArmed = true
			m.confirm = nil
			m.statusMsg = "A prompt is still running. Press Ctrl+C or Ctrl+Q again to quit."
			return m, nil
		}
		m.cancel()
		return m, tea.Quit
	}
	if m.quitArmed {
		m.quitArmed = false
		m.statusMsg = ""
	}

	// A pending destructive action consumes the next keypress.
	if m.confirm != nil {
		c := m.confirm
		m.confirm = nil
		if key == "y" || key == "Y" {
			m.statusMsg = ""
			return m.withOp(c.label, c.cmd)
		}
		m.statusMsg = "Cancelled."
		return m, nil
	}

	if key == "ctrl+x" && m.busy {
		return m.cancelCurrentRun()
	}

	// Modal handling takes priority.
	if m.modal != modalNone {
		return m.handleModalKey(msg)
	}

	switch key {
	case "ctrl+b":
		m.showDrawer = !m.showDrawer
		if !m.showDrawer {
			m.focus = focusPrompt
			m.promptInput.Focus()
		}
		m.resizeLayout()
		m.rebuildViewport()
		return m, nil

	case "ctrl+o":
		m.openOrchestratorModal()
		return m, nil

	case "ctrl+g":
		m.modal = modalAttention
		m.promptInput.Blur()
		return m, nil

	case "tab":
		if m.drawerVisible() {
			if m.focus == focusPrompt {
				m.focus = focusDrawer
				m.promptInput.Blur()
			} else {
				m.focus = focusPrompt
				m.promptInput.Focus()
			}
		}
		return m, nil

	case "pgup", "pgdown":
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		return m, cmd
	}

	if m.focus == focusDrawer {
		return m.handleDrawerKey(msg)
	}

	// Prompt input focused.
	switch key {
	case "esc":
		if m.busy {
			return m.cancelCurrentRun()
		}
	case "enter":
		raw := strings.TrimSpace(m.promptInput.Value())
		if raw == "" {
			return m, nil
		}
		m.promptInput.SetValue("")
		if strings.HasPrefix(raw, "/") {
			return m.executeSlashCommand(raw)
		}
		if m.busy {
			m.statusMsg = "Orchestrator is still running..."
			return m, nil
		}
		return m.startPrompt(raw)
	}

	var cmd tea.Cmd
	m.promptInput, cmd = m.promptInput.Update(msg)
	return m, cmd
}

func (m Model) handleDrawerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.focus = focusPrompt
		m.promptInput.Focus()
		return m, nil
	case "1":
		m.drawerTab = tabWorktrees
		m.selected = 0
		return m, nil
	case "2":
		m.drawerTab = tabMemory
		m.selected = 0
		return m, nil
	case "3":
		m.drawerTab = tabQuotas
		m.selected = 0
		return m, nil
	case "up", "k":
		if m.selected > 0 {
			m.selected--
		}
		return m, nil
	case "down", "j":
		m.selected++
		m.clampSelection()
		return m, nil
	case "r":
		m.statusMsg = "Refreshing..."
		return m, m.fetchStateCmd()
	}

	switch m.drawerTab {
	case tabWorktrees:
		switch msg.String() {
		case "d":
			if ws := m.selectedWorkspace(); ws != nil {
				return m.withOp("diff "+ws.Name, m.workspaceDiffCmd(ws))
			}
		case "h":
			if ws := m.selectedWorkspace(); ws != nil && !ws.IsMain {
				m.openHandoffModal(ws)
			} else {
				m.statusMsg = "Select a non-main worktree to hand off."
			}
		case "a":
			if pm := m.selectedPendingMerge(); pm != nil {
				m.askConfirm(fmt.Sprintf("Approve merge %s into the base branch?", pm.ID), "approve merge "+pm.ID, m.approveMergeCmd(pm.ID))
			}
		case "x":
			if pm := m.selectedPendingMerge(); pm != nil {
				m.askConfirm(fmt.Sprintf("Reject merge %s?", pm.ID), "reject merge "+pm.ID, m.rejectMergeCmd(pm.ID))
			}
		}

	case tabMemory:
		if entry := m.selectedMemory(); entry != nil {
			switch msg.String() {
			case "p":
				return m.withOp("promote memory "+entry.TopicKey, m.promoteMemoryCmd(entry.ID, store.MemoryStatusCanonical))
			case "x":
				m.askConfirm(fmt.Sprintf("Archive memory entry %s (%s)?", entry.TopicKey, entry.ID), "archive memory "+entry.TopicKey, m.promoteMemoryCmd(entry.ID, store.MemoryStatusArchived))
			}
		}
	}
	return m, nil
}

// askConfirm arms a destructive action; the next "y" keypress executes it and
// any other key cancels it.
func (m *Model) askConfirm(prompt, label string, cmd tea.Cmd) {
	m.confirm = &confirmAction{prompt: prompt, label: label, cmd: cmd}
	m.statusMsg = ""
}

// startOp wraps an action command so the pending-ops indicator is shown until
// its actionResultMsg arrives.
func (m *Model) startOp(label string, cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	m.pendingOps++
	m.pendingLabel = label
	wrapped := func() tea.Msg {
		res, ok := cmd().(actionResultMsg)
		if !ok {
			return actionResultMsg{op: true}
		}
		res.op = true
		return res
	}
	return tea.Batch(m.spinner.Tick, wrapped)
}

// withOp starts a tracked operation and returns the updated model with its
// command. Use it instead of `return m, m.startOp(...)`, whose evaluation
// order between m and the pointer-receiver call is unspecified.
func (m Model) withOp(label string, cmd tea.Cmd) (tea.Model, tea.Cmd) {
	c := m.startOp(label, cmd)
	return m, c
}

// spinning reports whether any in-flight work should animate the spinner.
func (m Model) spinning() bool {
	return m.busy || m.pendingOps > 0
}

// cancelCurrentRun requests cancellation of the in-flight orchestrator run.
func (m Model) cancelCurrentRun() (tea.Model, tea.Cmd) {
	if m.currentRunID == "" {
		m.statusMsg = "The run has not started yet. Try cancelling again in a moment."
		return m, nil
	}
	runID := m.currentRunID
	m.statusMsg = "Cancelling run " + runID + "..."
	return m.withOp("cancel run "+runID, m.cancelRunCmd(runID))
}

func (m *Model) setErr(text string) {
	m.lastErr = text
	m.pollErr = false
}

func (m *Model) openOrchestratorModal() {
	choices := m.availableAgentIDs()
	idx := 0
	for i, c := range choices {
		if c == m.session.OrchestratorAgent {
			idx = i
			break
		}
	}
	m.modal = modalOrchestrator
	m.modalChoices = choices
	m.modalChoiceIdx = idx
	m.orchestratorEditingModel = false
	m.orchestratorSuggestionOffset = 0
	m.orchestratorModelFilter = ""
	m.promptInput.Blur()
}

func (m *Model) openHandoffModal(ws *store.Workspace) {
	m.modal = modalHandoff
	m.handoffWS = ws
	m.modalChoices = m.availableAgentIDs()
	m.modalChoiceIdx = 0
	m.handoffSelecting = true
	m.handoffInput.SetValue("")
	m.handoffInput.Blur()
	m.promptInput.Blur()
}

// startPrompt shows a prompt in the transcript and sends it to the
// orchestrator.
func (m Model) startPrompt(raw string) (tea.Model, tea.Cmd) {
	m.busy = true
	m.currentRunID = ""
	m.lastErr = ""
	m.pollErr = false
	m.appendTranscript(transcriptItem{
		Role:    "user",
		Text:    raw,
		Created: time.Now(),
	})
	return m, tea.Batch(m.spinner.Tick, m.sendPromptCmd(raw))
}

func (m Model) handleModalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "esc" {
		m.modal = modalNone
		m.handoffInput.Blur()
		m.orchestratorModelInput.Blur()
		if m.focus == focusPrompt {
			m.promptInput.Focus()
		}
		return m, nil
	}

	switch m.modal {
	case modalOrchestrator:
		if m.orchestratorEditingModel {
			return m.handleOrchestratorModelKey(msg)
		}
		switch key {
		case "up", "k":
			if m.modalChoiceIdx > 0 {
				m.modalChoiceIdx--
			}
		case "down", "j":
			if m.modalChoiceIdx < len(m.modalChoices)-1 {
				m.modalChoiceIdx++
			}
		case "enter":
			if len(m.modalChoices) > 0 {
				agent := m.modalChoices[m.modalChoiceIdx]
				m.orchestratorEditingModel = true
				m.orchestratorModelInput.SetValue("")
				if agent == m.session.OrchestratorAgent {
					m.orchestratorModelInput.SetValue(m.session.OrchestratorModel)
				}
				m.orchestratorModelInput.CursorEnd()
				m.orchestratorModelInput.Placeholder = m.orchestratorDefaultModel(agent)
				m.orchestratorSuggestionOffset = 0
				m.orchestratorModelFilter = ""
				m.syncOrchestratorSuggestionOffset(agent)
				cmd := m.orchestratorModelInput.Focus()
				return m, cmd
			}
		}

	case modalHandoff:
		if m.handoffSelecting {
			switch key {
			case "up", "k":
				if m.modalChoiceIdx > 0 {
					m.modalChoiceIdx--
				}
			case "down", "j":
				if m.modalChoiceIdx < len(m.modalChoices)-1 {
					m.modalChoiceIdx++
				}
			case "enter":
				m.handoffSelecting = false
				m.handoffInput.Focus()
			}
			return m, nil
		}
		if key == "enter" {
			instr := strings.TrimSpace(m.handoffInput.Value())
			if instr == "" {
				instr = "Pick up the remaining work in this worktree."
			}
			ws := m.handoffWS
			toAgent := m.modalChoices[m.modalChoiceIdx]
			m.modal = modalNone
			m.handoffInput.Blur()
			m.focus = focusPrompt
			m.promptInput.Focus()
			return m.withOp("hand off "+ws.Name+" to "+toAgent, m.handoffCmd(ws, toAgent, instr))
		}
		var cmd tea.Cmd
		m.handoffInput, cmd = m.handoffInput.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m Model) handleOrchestratorModelKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	agent := m.modalChoices[m.modalChoiceIdx]
	key := msg.String()
	switch key {
	case "enter":
		m.modal = modalNone
		m.orchestratorModelInput.Blur()
		m.focus = focusPrompt
		m.promptInput.Focus()
		return m.withOp("switch orchestrator to "+agent, m.switchOrchestratorCmd(agent, strings.TrimSpace(m.orchestratorModelInput.Value())))
	case "tab":
		choices := m.orchestratorModelSuggestions(agent)
		if len(choices) > 0 {
			next := choices[0]
			for i, choice := range choices {
				if choice == m.orchestratorModelInput.Value() {
					next = ""
					if i+1 < len(choices) {
						next = choices[i+1]
					}
					break
				}
			}
			m.orchestratorModelInput.SetValue(next)
			m.orchestratorModelInput.CursorEnd()
			m.syncOrchestratorSuggestionOffset(agent)
		}
		return m, nil
	case "up", "down":
		choices := m.orchestratorModelSuggestions(agent)
		if len(choices) > 0 {
			idx := m.orchestratorSuggestionIndex(choices)
			if key == "up" {
				if idx < 0 {
					idx = len(choices) - 1
				} else if idx > 0 {
					idx--
				}
			} else {
				if idx < 0 {
					idx = 0
				} else if idx < len(choices)-1 {
					idx++
				}
			}
			m.orchestratorModelInput.SetValue(choices[idx])
			m.orchestratorModelInput.CursorEnd()
			m.syncOrchestratorSuggestionOffset(agent)
		}
		return m, nil
	}
	before := m.orchestratorModelInput.Value()
	var cmd tea.Cmd
	m.orchestratorModelInput, cmd = m.orchestratorModelInput.Update(msg)
	if value := m.orchestratorModelInput.Value(); value != before {
		m.orchestratorModelFilter = strings.TrimSpace(value)
	}
	m.syncOrchestratorSuggestionOffset(agent)
	return m, cmd
}

const orchestratorModelRows = 6

func (m Model) orchestratorModelSuggestions(agent string) []string {
	choices := m.agentHealth(agent).ModelChoices
	if m.orchestratorModelFilter == "" {
		return choices
	}
	query := strings.ToLower(m.orchestratorModelFilter)
	out := make([]string, 0, len(choices))
	for _, choice := range choices {
		if strings.Contains(strings.ToLower(choice), query) {
			out = append(out, choice)
		}
	}
	return out
}

func (m Model) orchestratorSuggestionIndex(choices []string) int {
	value := strings.TrimSpace(m.orchestratorModelInput.Value())
	for i, choice := range choices {
		if choice == value {
			return i
		}
	}
	return -1
}

func (m *Model) syncOrchestratorSuggestionOffset(agent string) {
	choices := m.orchestratorModelSuggestions(agent)
	if len(choices) == 0 {
		m.orchestratorSuggestionOffset = 0
		return
	}
	idx := m.orchestratorSuggestionIndex(choices)
	if idx < 0 {
		m.orchestratorSuggestionOffset = 0
		return
	}
	if idx < m.orchestratorSuggestionOffset {
		m.orchestratorSuggestionOffset = idx
	}
	if idx >= m.orchestratorSuggestionOffset+orchestratorModelRows {
		m.orchestratorSuggestionOffset = idx - orchestratorModelRows + 1
	}
	maxOffset := len(choices) - orchestratorModelRows
	if maxOffset < 0 {
		maxOffset = 0
	}
	if m.orchestratorSuggestionOffset > maxOffset {
		m.orchestratorSuggestionOffset = maxOffset
	}
	if m.orchestratorSuggestionOffset < 0 {
		m.orchestratorSuggestionOffset = 0
	}
}

func (m *Model) handleSSEEvent(env events.Envelope) {
	payloadBytes, _ := json.Marshal(env.Payload)
	switch env.Type {
	case "attention.changed":
		m.handleAttentionEvent(payloadBytes)

	case "run.status":
		var identity runIdentity
		if json.Unmarshal(payloadBytes, &identity) == nil && env.RunID != "" && identity.Agent != "" {
			if identity.Model == "" {
				identity.Model = m.runLabels[env.RunID].Model
			}
			m.labelRun(env.RunID, identity)
		}
		var p struct {
			Status string `json:"status"`
			Role   string `json:"role"`
		}
		if m.busy && json.Unmarshal(payloadBytes, &p) == nil &&
			p.Status == store.RunRunning && p.Role == store.RoleOrchestrator {
			m.currentRunID = env.RunID
		}

	case "run.model":
		var ev adapter.StreamEvent
		if json.Unmarshal(payloadBytes, &ev) == nil && ev.Model != "" && env.RunID != "" {
			if identity := m.runLabels[env.RunID]; identity.Model == "" {
				identity.Model = ev.Model
				m.labelRun(env.RunID, identity)
			}
		}

	case "run.text":
		var ev adapter.StreamEvent
		if json.Unmarshal(payloadBytes, &ev) == nil && ev.Text != "" {
			if len(m.transcript) > 0 && m.transcript[len(m.transcript)-1].RunID == env.RunID && m.transcript[len(m.transcript)-1].Role == "assistant" {
				atBottom := m.viewport.AtBottom()
				m.transcript[len(m.transcript)-1].Text += ev.Text
				m.rebuildViewport()
				if atBottom {
					m.viewport.GotoBottom()
				}
				return
			}
			m.appendTranscript(transcriptItem{
				RunID:   env.RunID,
				Role:    "assistant",
				Text:    ev.Text,
				Created: env.Timestamp,
			})
		}

	case "run.tool_call":
		var ev adapter.StreamEvent
		if json.Unmarshal(payloadBytes, &ev) == nil {
			args := truncateLine(ev.ToolArgs, 121)
			m.appendTranscript(transcriptItem{
				RunID:   env.RunID,
				Role:    "tool",
				Text:    fmt.Sprintf("%s(%s)", ev.ToolName, args),
				Created: env.Timestamp,
			})
		}

	case "run.handoff":
		var p map[string]any
		if json.Unmarshal(payloadBytes, &p) == nil {
			m.appendTranscript(transcriptItem{
				RunID:   env.RunID,
				Role:    "handoff",
				Text:    fmt.Sprintf("Handed off %v -> %v (checkpoint %v)", p["workspace"], p["to_agent"], p["checkpoint_id"]),
				Created: env.Timestamp,
			})
		}

	case "run.error":
		var p map[string]any
		if json.Unmarshal(payloadBytes, &p) == nil {
			m.appendTranscript(transcriptItem{
				RunID:   env.RunID,
				Role:    "error",
				Text:    fmt.Sprintf("%v", p["error"]),
				Created: env.Timestamp,
			})
		}

	case "merge.pending":
		var pm store.PendingMerge
		if json.Unmarshal(payloadBytes, &pm) == nil {
			m.appendTranscript(transcriptItem{
				Role:    "system",
				Text:    fmt.Sprintf("Merge approval requested: %s (strategy=%s). Open Worktrees drawer or run /merge approve %s", pm.ID, pm.Strategy, pm.ID),
				Created: env.Timestamp,
			})
		}

	case "workspace.merged":
		var p map[string]any
		if json.Unmarshal(payloadBytes, &p) == nil {
			m.appendTranscript(transcriptItem{
				Role:    "system",
				Text:    fmt.Sprintf("Merged %v -> %v", p["workspace"], p["commit_sha"]),
				Created: env.Timestamp,
			})
		}

	case "session.orchestrator_switched":
		var sess store.Session
		if json.Unmarshal(payloadBytes, &sess) == nil && sess.ID == m.session.ID {
			m.session = &sess
		}
	}
}

func (m *Model) labelRun(runID string, identity runIdentity) {
	if m.runLabels[runID] != identity {
		m.runLabels[runID] = identity
		if m.hasRunText(runID) {
			m.rebuildViewport()
		}
	}
}

const maxTranscriptItems = 1000

func (m *Model) appendTranscript(item transcriptItem) {
	m.transcript = append(m.transcript, item)
	if len(m.transcript) > maxTranscriptItems {
		drop := len(m.transcript) - maxTranscriptItems
		m.transcript = append([]transcriptItem(nil), m.transcript[drop:]...)
	}
	m.rebuildViewport()
	m.viewport.GotoBottom()
}

func (m *Model) hasRunText(runID string) bool {
	for i := len(m.transcript) - 1; i >= 0; i-- {
		if m.transcript[i].RunID == runID && m.transcript[i].Role == "assistant" {
			return true
		}
	}
	return false
}

func (m *Model) availableAgentIDs() []string {
	if len(m.agents) == 0 {
		return []string{"claude", "codex", "opencode", "agy"}
	}
	out := make([]string, 0, len(m.agents))
	for _, a := range m.agents {
		out = append(out, a.AgentID)
	}
	return out
}

func (m Model) agentHealth(agent string) adapter.HealthStatus {
	for _, status := range m.agents {
		if status.AgentID == agent {
			return status
		}
	}
	return adapter.HealthStatus{}
}

func (m Model) orchestratorDefaultModel(agent string) string {
	if configured := m.agentHealth(agent).DefaultModel; configured != "" {
		return configured
	}
	return "CLI default"
}

func (m *Model) selectedWorkspace() *store.Workspace {
	if m.drawerTab != tabWorktrees || m.selected < 0 || m.selected >= len(m.workspaces) {
		return nil
	}
	return m.workspaces[m.selected]
}

func (m *Model) selectedPendingMerge() *store.PendingMerge {
	if m.drawerTab != tabWorktrees {
		return nil
	}
	idx := m.selected - len(m.workspaces)
	if idx < 0 || idx >= len(m.merges) {
		return nil
	}
	return m.merges[idx]
}

func (m *Model) selectedMemory() *store.MemoryEntry {
	if m.drawerTab != tabMemory || m.selected < 0 || m.selected >= len(m.memory) {
		return nil
	}
	return m.memory[m.selected]
}

func (m *Model) clampSelection() {
	var total int
	switch m.drawerTab {
	case tabWorktrees:
		total = len(m.workspaces) + len(m.merges)
	case tabMemory:
		total = len(m.memory)
	case tabQuotas:
		total = len(m.quotas)
	}
	if total == 0 {
		m.selected = 0
		return
	}
	if m.selected >= total {
		m.selected = total - 1
	}
	if m.selected < 0 {
		m.selected = 0
	}
}

// drawerVisible reports whether the drawer is both enabled and wide enough to render.
func (m Model) drawerVisible() bool {
	return m.showDrawer && m.width >= minDrawerTermWidth
}

const (
	minDrawerTermWidth = 90
	// chromeHeight is the fixed vertical overhead around the body panes:
	// top bar (2 lines + border), body pane borders (2), prompt bar (3),
	// footer status line and hints line (2).
	chromeHeight = 3 + 2 + 3 + 2
)

// layoutDims holds the computed pane geometry shared by View and resizeLayout.
type layoutDims struct {
	drawerW      int // total rendered drawer width including border; 0 when hidden
	mainPaneW    int // lipgloss Width() of the main pane (content + padding)
	mainContentW int // usable transcript width inside the main pane
	bodyH        int // content height of the body panes
}

func (m Model) layout() layoutDims {
	drawerW := 0
	if m.drawerVisible() {
		drawerW = max(36, m.width/3)
	}
	paneW := max(30, m.width-drawerW-2)
	return layoutDims{
		drawerW:      drawerW,
		mainPaneW:    paneW,
		mainContentW: paneW - 2,
		bodyH:        max(6, m.height-chromeHeight),
	}
}

func (m *Model) resizeLayout() {
	l := m.layout()
	m.viewport.Width = l.mainContentW
	m.viewport.Height = l.bodyH
	m.promptInput.Width = max(20, m.width-6)
	m.handoffInput.Width = min(60, max(24, m.width-20))
}
