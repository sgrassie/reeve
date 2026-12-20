package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stuart/reeve/internal/store"
)

const decideUsage = "Usage: /decide [<decision_id>] <option number>"

// applyDecisions stores this session's open decisions and shows each new one
// in the transcript once.
func (m *Model) applyDecisions(open []*store.Decision) {
	m.decisions = open
	if m.shownDecisions == nil {
		m.shownDecisions = map[string]bool{}
	}
	for _, d := range open {
		if m.shownDecisions[d.ID] {
			continue
		}
		m.shownDecisions[d.ID] = true
		m.appendTranscript(transcriptItem{Role: "system", Text: decisionCard(d), Created: d.CreatedAt})
	}
}

// decisionCard renders a decision as transcript text.
func decisionCard(d *store.Decision) string {
	var b strings.Builder
	who := "The orchestrator"
	if d.Role == store.RoleWorker {
		who = "A worker"
		if d.AgentID != "" {
			who = "Worker " + sanitizeText(d.AgentID, false)
		}
	}
	fmt.Fprintf(&b, "? %s asks: %s\n", who, sanitizeText(d.Question, false))
	for i, o := range d.Options {
		line := fmt.Sprintf("  %d. %s", i+1, sanitizeText(o.Label, false))
		if i == d.Recommended {
			line += " (recommended)"
		}
		if o.Consequence != "" {
			line += " - " + sanitizeText(o.Consequence, false)
		}
		b.WriteString(line + "\n")
	}
	if d.Reversible {
		b.WriteString("  It carries on with the recommendation meanwhile.\n")
	} else {
		b.WriteString("  It has stopped until you answer.\n")
	}
	fmt.Fprintf(&b, "  Answer with /decide %d, or /decide %s <n>", d.Recommended+1, d.ID)
	return b.String()
}

// decide answers the oldest open decision, or the one named.
func (m Model) decide(args []string) (tea.Model, tea.Cmd) {
	fail := func(text string) (tea.Model, tea.Cmd) {
		m.appendTranscript(transcriptItem{Role: "error", Text: text, Created: time.Now()})
		return m, nil
	}
	if len(m.decisions) == 0 && len(args) < 2 {
		return fail("No question is waiting for your answer.")
	}
	var target *store.Decision
	var choice string
	switch len(args) {
	case 1:
		target, choice = m.decisions[0], args[0]
	case 2:
		for _, d := range m.decisions {
			if d.ID == args[0] {
				target = d
			}
		}
		choice = args[1]
		if target == nil {
			// Not one of this session's open decisions: let the daemon judge.
			n, err := strconv.Atoi(choice)
			if err != nil || n < 1 {
				return fail(decideUsage)
			}
			return m.withOp("answer "+args[0], m.answerDecisionCmd(args[0], n-1))
		}
	default:
		return fail(decideUsage)
	}
	n, err := strconv.Atoi(choice)
	if err != nil || n < 1 || n > len(target.Options) {
		return fail(decideUsage)
	}
	return m.withOp("answer "+target.ID, m.answerDecisionCmd(target.ID, n-1))
}

func (m Model) answerDecisionCmd(id string, option int) tea.Cmd {
	return func() tea.Msg {
		d, err := m.cl.AnswerDecision(m.ctx, id, option)
		if err != nil {
			return actionResultMsg{err: err}
		}
		return actionResultMsg{notice: "Answered: " + d.Options[*d.Chosen].Label, refresh: true}
	}
}
