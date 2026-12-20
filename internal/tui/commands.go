package tui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stuart/reeve/internal/client"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/store"
)

func tickCmd() tea.Cmd {
	return tea.Tick(15*time.Second, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func (m Model) fetchStateCmd() tea.Cmd {
	return func() tea.Msg {
		health, err := m.cl.Health(m.ctx)
		if err != nil {
			return stateSnapshotMsg{err: err}
		}
		workspaces, err := m.cl.ListWorkspaces(m.ctx, m.project.ID)
		if err != nil {
			return stateSnapshotMsg{err: fmt.Errorf("list workspaces: %w", err)}
		}
		merges, err := m.cl.ListMerges(m.ctx, m.project.ID, store.MergeStatusPending)
		if err != nil {
			return stateSnapshotMsg{err: fmt.Errorf("list merges: %w", err)}
		}
		mem, err := m.cl.ListMemory(m.ctx, m.project.ID, "", "", "")
		if err != nil {
			return stateSnapshotMsg{err: fmt.Errorf("list memory: %w", err)}
		}
		decisions, err := m.cl.SessionDecisions(m.ctx, m.session.ID, store.DecisionOpen)
		if err != nil {
			return stateSnapshotMsg{err: fmt.Errorf("list decisions: %w", err)}
		}
		checklist, err := m.cl.Checklist(m.ctx, m.session.ID)
		if err != nil {
			return stateSnapshotMsg{err: fmt.Errorf("load checklist: %w", err)}
		}
		return stateSnapshotMsg{
			decisions:  decisions,
			checklist:  checklist,
			agents:     health.Fleet.Agents,
			models:     health.Fleet.Models,
			quotas:     health.Fleet.Quotas,
			workspaces: workspaces,
			merges:     merges,
			memory:     mem,
		}
	}
}

func (m Model) connectSSECmd() tea.Cmd {
	return func() tea.Msg {
		ch, err := m.cl.StreamEvents(m.ctx, m.session.ID)
		if err != nil {
			return sseClosedMsg{err: err}
		}
		return sseConnectedMsg{ch: ch}
	}
}

func waitSSECmd(ch <-chan events.Envelope) tea.Cmd {
	return func() tea.Msg {
		env, ok := <-ch
		if !ok {
			return sseClosedMsg{}
		}
		return sseEventMsg{env: env}
	}
}

func (m Model) sendPromptCmd(prompt string) tea.Cmd {
	return func() tea.Msg {
		run, err := m.cl.SendPrompt(m.ctx, m.session.ID, prompt)
		return promptDoneMsg{run: run, err: err}
	}
}

// templateRenderedMsg carries a template's orchestrator prompt.
type templateRenderedMsg struct {
	prompt string
	err    error
}

func (m Model) renderTemplateCmd(name, extra string) tea.Cmd {
	return func() tea.Msg {
		prompt, err := m.cl.RenderTemplate(m.ctx, m.project.ID, name, extra, "")
		if err != nil {
			return templateRenderedMsg{err: fmt.Errorf("template %s: %w", name, err)}
		}
		return templateRenderedMsg{prompt: prompt}
	}
}

func (m Model) listTemplatesCmd() tea.Cmd {
	return func() tea.Msg {
		templates, err := m.cl.ListTemplates(m.ctx, m.project.ID)
		if err != nil {
			return actionResultMsg{err: fmt.Errorf("list templates: %w", err)}
		}
		if len(templates) == 0 {
			return actionResultMsg{notice: "No templates configured. Add [templates.<name>] to your config."}
		}
		lines := []string{"Templates (run with /template <name> [extra instructions]):"}
		for _, t := range templates {
			agent := t.Agent
			if t.Model != "" {
				agent += "/" + t.Model
			}
			line := fmt.Sprintf("  %-20s %s", t.Name, agent)
			if t.Description != "" {
				line += "  " + t.Description
			}
			lines = append(lines, line)
		}
		return actionResultMsg{notice: strings.Join(lines, "\n")}
	}
}

func (m Model) cancelRunCmd(runID string) tea.Cmd {
	return func() tea.Msg {
		if err := m.cl.CancelRun(m.ctx, runID); err != nil {
			return actionResultMsg{err: fmt.Errorf("cancel run %s: %w", runID, err)}
		}
		return actionResultMsg{notice: fmt.Sprintf("Cancellation requested for run %s", runID)}
	}
}

func (m Model) switchOrchestratorCmd(agent, model string) tea.Cmd {
	return func() tea.Msg {
		sess, err := m.cl.SwitchOrchestrator(m.ctx, m.session.ID, agent, model)
		if err != nil {
			return actionResultMsg{err: err}
		}
		model := sess.OrchestratorModel
		if model == "" {
			model = m.orchestratorDefaultModel(sess.OrchestratorAgent)
		}
		return actionResultMsg{
			session: sess,
			notice:  fmt.Sprintf("Primary orchestrator set to %s (%s)", sess.OrchestratorAgent, model),
			refresh: true,
		}
	}
}

func (m Model) workspaceDiffCmd(ws *store.Workspace) tea.Cmd {
	return func() tea.Msg {
		stat, patch, err := m.cl.WorkspaceDiff(m.ctx, ws.ID, "base")
		if err != nil {
			return actionResultMsg{err: err}
		}
		out := fmt.Sprintf("Diff for %s:\n%s\n%s", ws.Name, stat, patch)
		if strings.TrimSpace(stat) == "" && strings.TrimSpace(patch) == "" {
			out = fmt.Sprintf("Worktree %s has no changes against base.", ws.Name)
		}
		return actionResultMsg{diff: out}
	}
}

func (m Model) handoffCmd(ws *store.Workspace, toAgent, instruction string) tea.Cmd {
	return func() tea.Msg {
		res, err := m.cl.HandoffWorkspace(m.ctx, ws.ID, m.session.ID, toAgent, "", instruction, true)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			notice:  fmt.Sprintf("Started handoff of %s -> %s (run %v)", ws.Name, toAgent, res["run_id"]),
			refresh: true,
		}
	}
}

func (m Model) approveMergeCmd(mergeID string) tea.Cmd {
	return func() tea.Msg {
		sha, err := m.cl.ApproveMerge(m.ctx, mergeID)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			notice:  fmt.Sprintf("Approved merge %s -> commit %s", mergeID, sha),
			refresh: true,
		}
	}
}

func (m Model) rejectMergeCmd(mergeID string) tea.Cmd {
	return func() tea.Msg {
		if err := m.cl.RejectMerge(m.ctx, mergeID); err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			notice:  fmt.Sprintf("Rejected merge %s", mergeID),
			refresh: true,
		}
	}
}

func (m Model) promoteMemoryCmd(id, status string) tea.Cmd {
	return func() tea.Msg {
		entry, err := m.cl.PromoteMemory(m.ctx, id, status)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{
			notice:  fmt.Sprintf("Memory %s (%s) -> %s", entry.ID, entry.TopicKey, entry.Status),
			refresh: true,
		}
	}
}

func (m Model) executeSlashCommand(raw string) (tea.Model, tea.Cmd) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return m, nil
	}
	switch fields[0] {
	case "/help":
		m.appendTranscript(transcriptItem{
			Role: "system",
			Text: strings.Join([]string{
				"Commands:",
				"  /orchestrator <agent> [model-id]                  Switch agent and model (omit ID for default)",
				"  /handoff <workspace> <agent> <instruction...>      Hand off worktree to another agent",
				"  /diff <workspace>                                  Show worktree diff",
				"  /memory put <key> <kind> <content...>              Write canonical project memory",
				"  /memory promote <id> [canonical|archived]          Promote or archive memory entry",
				"  /merge approve <id> | /merge reject <id>           Resolve a pending merge",
				"  /quota calibrate <pool> <resets_in> [5h|7d]        Snap quota reset countdown",
				"  /template [<name> [extra instructions...]]         List templates, or ask the orchestrator to run one",
				"  /progress                                          Show the orchestrator's progress checklist",
				"  /decide [<decision_id>] <option>                   Answer a question an agent asked (options from 1)",
				"  /resolve | /reopen                                 Mark this session resolved, or reopen it",
				"  /snooze <duration> | /unsnooze                     Hide this session until later (e.g. 2h, 30m)",
				"  /pause | /resume                                   Stop or restart all agent runs in this project",
				"  /instructions                                      Show this project's standing instructions",
				"  /outputs                                           List this project's outputs (reports and other deliverables)",
				"  /btw <title...>                                    Start a side quest session for a separate question",
				"  /fork <checkpoint_id> [title...]                   Start a session in a new worktree from a checkpoint",
				"  /refresh                                           Reload state from daemon",
			}, "\n"),
			Created: time.Now(),
		})
		return m, nil

	case "/template", "/tpl":
		if len(fields) < 2 {
			return m, m.listTemplatesCmd()
		}
		if m.busy {
			m.statusMsg = "Orchestrator is still running..."
			return m, nil
		}
		name := fields[1]
		extra := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), fields[0])), name))
		return m, m.renderTemplateCmd(name, extra)

	case "/progress":
		m.appendTranscript(transcriptItem{Role: "system", Text: checklistText(m.checklist), Created: time.Now()})
		return m, nil

	case "/decide":
		return m.decide(fields[1:])

	case "/resolve", "/reopen":
		resolved := fields[0] == "/resolve"
		return m.withOp(strings.TrimPrefix(fields[0], "/")+" session", func() tea.Msg {
			sess, err := m.cl.ResolveSession(m.ctx, m.session.ID, resolved)
			if err != nil {
				return actionResultMsg{err: err}
			}
			verb := "reopened"
			if sess.Resolved {
				verb = "resolved"
			}
			return actionResultMsg{notice: "Session " + verb}
		})

	case "/snooze":
		var d time.Duration
		var err error
		if len(fields) == 2 {
			d, err = time.ParseDuration(fields[1])
		}
		if len(fields) != 2 || err != nil || d <= 0 {
			m.appendTranscript(transcriptItem{Role: "error", Text: "Usage: /snooze <duration>, for example /snooze 2h", Created: time.Now()})
			return m, nil
		}
		until := time.Now().Add(d)
		return m.withOp("snooze session", func() tea.Msg {
			if _, err := m.cl.SnoozeSession(m.ctx, m.session.ID, &until); err != nil {
				return actionResultMsg{err: err}
			}
			return actionResultMsg{notice: "Session snoozed until " + until.Local().Format("Mon 15:04") + ". Sending a prompt wakes it."}
		})

	case "/unsnooze":
		return m.withOp("unsnooze session", func() tea.Msg {
			if _, err := m.cl.SnoozeSession(m.ctx, m.session.ID, nil); err != nil {
				return actionResultMsg{err: err}
			}
			return actionResultMsg{notice: "Session unsnoozed"}
		})

	case "/pause", "/resume":
		paused := fields[0] == "/pause"
		return m.withOp(strings.TrimPrefix(fields[0], "/")+" project", func() tea.Msg {
			if _, err := m.cl.PauseProject(m.ctx, m.project.ID, paused); err != nil {
				return actionResultMsg{err: err}
			}
			if paused {
				return actionResultMsg{notice: "Project paused: active runs were cancelled and no new runs will start until /resume"}
			}
			return actionResultMsg{notice: "Project resumed"}
		})

	case "/outputs":
		return m, func() tea.Msg {
			list, dir, err := m.cl.ListOutputs(m.ctx, m.project.ID)
			if err != nil {
				return actionResultMsg{err: err}
			}
			if len(list) == 0 {
				return actionResultMsg{notice: "No outputs yet. Agents save reports and other deliverables there with files_put. Folder: " + dir}
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Project outputs (%s):\n", dir)
			for _, o := range list {
				by := o.AgentID
				if by == "" {
					by = "you"
				}
				fmt.Fprintf(&b, "  %s  %d bytes  by %s\n", o.Path, o.Size, by)
			}
			b.WriteString("Download one with: reeve outputs get <path> -o <file>, or from the Web UI's Outputs view")
			return actionResultMsg{notice: b.String()}
		}

	case "/instructions":
		return m, func() tea.Msg {
			in, err := m.cl.GetInstructions(m.ctx, m.project.ID, 0)
			if err != nil {
				return actionResultMsg{err: err}
			}
			if in.Body == "" {
				return actionResultMsg{notice: "No project instructions yet. Add them in the Web UI's Memory view or with: reeve instructions edit"}
			}
			return actionResultMsg{notice: fmt.Sprintf("Project instructions (version %d):\n%s", in.Version, in.Body)}
		}

	case "/btw":
		title := strings.Join(fields[1:], " ")
		if title == "" {
			m.appendTranscript(transcriptItem{Role: "error", Text: "Usage: /btw <title...>", Created: time.Now()})
			return m, nil
		}
		return m.withOp("start side quest", m.forkCmd(title, ""))

	case "/fork":
		if len(fields) < 2 {
			m.appendTranscript(transcriptItem{Role: "error", Text: "Usage: /fork <checkpoint_id> [title...]", Created: time.Now()})
			return m, nil
		}
		return m.withOp("fork session", m.forkCmd(strings.Join(fields[2:], " "), fields[1]))

	case "/refresh":
		m.statusMsg = "Refreshing state..."
		return m, m.fetchStateCmd()

	case "/orchestrator", "/orch":
		if len(fields) < 2 {
			m.openOrchestratorModal()
			return m, nil
		}
		model := strings.Join(fields[2:], " ")
		return m.withOp("switch orchestrator to "+fields[1], m.switchOrchestratorCmd(fields[1], model))

	case "/handoff":
		if len(fields) < 4 {
			m.appendTranscript(transcriptItem{Role: "error", Text: "Usage: /handoff <workspace_name> <to_agent> <instruction...>", Created: time.Now()})
			return m, nil
		}
		wsName, toAgent := fields[1], fields[2]
		instr := strings.Join(fields[3:], " ")
		for _, ws := range m.workspaces {
			if ws.Name == wsName {
				return m.withOp("hand off "+ws.Name+" to "+toAgent, m.handoffCmd(ws, toAgent, instr))
			}
		}
		m.appendTranscript(transcriptItem{Role: "error", Text: fmt.Sprintf("Workspace %q not found", wsName), Created: time.Now()})
		return m, nil

	case "/diff":
		if len(fields) < 2 {
			m.appendTranscript(transcriptItem{Role: "error", Text: "Usage: /diff <workspace_name>", Created: time.Now()})
			return m, nil
		}
		for _, ws := range m.workspaces {
			if ws.Name == fields[1] {
				return m.withOp("diff "+ws.Name, m.workspaceDiffCmd(ws))
			}
		}
		m.appendTranscript(transcriptItem{Role: "error", Text: fmt.Sprintf("Workspace %q not found", fields[1]), Created: time.Now()})
		return m, nil

	case "/memory":
		if len(fields) >= 5 && fields[1] == "put" {
			key, kind := fields[2], fields[3]
			content := strings.Join(fields[4:], " ")
			return m.withOp("save memory "+key, func() tea.Msg {
				e, err := m.cl.PutMemory(m.ctx, m.project.ID, key, kind, content, nil)
				if err != nil {
					return actionResultMsg{err: err}
				}
				return actionResultMsg{notice: fmt.Sprintf("Saved canonical memory %s (%s)", e.ID, e.TopicKey), refresh: true}
			})
		}
		if len(fields) >= 3 && fields[1] == "promote" {
			st := store.MemoryStatusCanonical
			if len(fields) >= 4 {
				st = fields[3]
			}
			return m.withOp("set memory "+fields[2]+" to "+st, m.promoteMemoryCmd(fields[2], st))
		}
		m.appendTranscript(transcriptItem{Role: "error", Text: "Usage: /memory put <key> <kind> <text> | /memory promote <id> [canonical|archived]", Created: time.Now()})
		return m, nil

	case "/merge":
		if len(fields) == 3 && fields[1] == "approve" {
			return m.withOp("approve merge "+fields[2], m.approveMergeCmd(fields[2]))
		}
		if len(fields) == 3 && fields[1] == "reject" {
			return m.withOp("reject merge "+fields[2], m.rejectMergeCmd(fields[2]))
		}
		m.appendTranscript(transcriptItem{Role: "error", Text: "Usage: /merge approve <id> | /merge reject <id>", Created: time.Now()})
		return m, nil

	case "/quota":
		if len(fields) >= 2 && fields[1] == "probe" {
			return m.withOp("probe quotas", func() tea.Msg {
				results, err := m.cl.ProbeQuotas(m.ctx)
				if err != nil {
					return actionResultMsg{err: err}
				}
				updated := 0
				for _, r := range results {
					if r.Updated {
						updated++
					}
				}
				return actionResultMsg{notice: fmt.Sprintf("Probed quotas (%d pools updated)", updated), refresh: true}
			})
		}
		if len(fields) >= 4 && fields[1] == "calibrate" {
			poolID, resetsIn := fields[2], fields[3]
			win := "5h"
			if len(fields) >= 5 {
				win = fields[4]
			}
			return m.withOp("calibrate "+poolID, func() tea.Msg {
				if err := m.cl.CalibrateQuota(m.ctx, poolID, win, resetsIn); err != nil {
					return actionResultMsg{err: err}
				}
				return actionResultMsg{notice: fmt.Sprintf("Calibrated %s (%s) reset in %s", poolID, win, resetsIn), refresh: true}
			})
		}
		m.appendTranscript(transcriptItem{Role: "error", Text: "Usage: /quota probe | /quota calibrate <pool> <duration> [5h|7d]", Created: time.Now()})
		return m, nil

	default:
		m.appendTranscript(transcriptItem{Role: "error", Text: fmt.Sprintf("Unknown command %q (type /help)", fields[0]), Created: time.Now()})
		return m, nil
	}
}

// Options configures the TUI.
type Options struct {
	// Notify is config.TUINotifyOff, TUINotifyBell or TUINotifyOSC9.
	Notify string
}

// Run launches the full-screen Bubble Tea TUI program.
func Run(cl *client.Client, proj *store.Project, sess *store.Session, opts Options) error {
	return RunContext(context.Background(), cl, proj, sess, opts)
}

// RunContext runs the TUI until the user quits or ctx is cancelled. On
// cancellation the terminal is restored and the error wraps
// tea.ErrProgramKilled.
func RunContext(ctx context.Context, cl *client.Client, proj *store.Project, sess *store.Session, opts Options) error {
	m := NewModel(cl, proj, sess)
	m.notifyMode = opts.Notify
	// Notifications go to stderr, which is normally the same terminal, so
	// they never interleave with the renderer's writes to stdout.
	m.notifyOut = os.Stderr
	_, err := newProgram(ctx, m).Run()
	return err
}

func newProgram(ctx context.Context, m tea.Model, opts ...tea.ProgramOption) *tea.Program {
	// Mouse reporting is deliberately left off so the terminal's native text
	// selection and copy keep working.
	return tea.NewProgram(m, append([]tea.ProgramOption{tea.WithAltScreen(), tea.WithContext(ctx)}, opts...)...)
}

// forkCmd starts a session linked to this one: a side quest without a
// checkpoint, or a fork in a new worktree with one. The TUI stays on this
// session, so the notice says how to open the new one.
func (m Model) forkCmd(title, checkpointID string) func() tea.Msg {
	return func() tea.Msg {
		sess, ws, err := m.cl.ForkSession(m.ctx, m.session.ID, title, checkpointID)
		if err != nil {
			return actionResultMsg{err: err}
		}
		if ws == nil {
			return actionResultMsg{notice: fmt.Sprintf("Started side quest %s %q. Open it in the Web UI.", sess.ID, sess.Title), refresh: true}
		}
		return actionResultMsg{notice: fmt.Sprintf("Forked %s %q in worktree %s. Open it in the Web UI.", sess.ID, sess.Title, ws.Name), refresh: true}
	}
}
