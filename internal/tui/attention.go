package tui

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/config"
)

// attentionMsg carries a fresh attention snapshot and the titles of every
// session, so the list can name sessions from other projects.
type attentionMsg struct {
	snap   attention.Snapshot
	titles map[string]string
	err    error
}

var reasonLabels = map[attention.Reason]string{
	attention.PendingMerge: "merge awaiting approval",
	attention.PRReady:      "pull request checks passed",
	attention.RunFailed:    "run failed",
	attention.RateLimited:  "quota limit reached",
	attention.DraftMemory:  "draft memory to review",
	attention.DecisionOpen: "question awaiting your answer",
}

func describeReasons(reasons []attention.Reason) string {
	parts := make([]string, len(reasons))
	for i, r := range reasons {
		label, ok := reasonLabels[r]
		if !ok {
			label = strings.ReplaceAll(string(r), "_", " ")
		}
		parts[i] = label
	}
	s := strings.Join(parts, ", ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// attentionNotification returns the bytes that signal a notification in the
// configured mode, or "" when notifications are off.
func attentionNotification(mode, text string) string {
	switch mode {
	case config.TUINotifyBell:
		return "\a"
	case config.TUINotifyOSC9:
		clean := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, text)
		return "\x1b]9;Reeve: " + clean + "\x07"
	}
	return ""
}

// fetchAttentionCmd loads the attention snapshot and all session titles.
func (m Model) fetchAttentionCmd() tea.Cmd {
	return func() tea.Msg {
		snap, err := m.cl.Attention(m.ctx)
		if err != nil {
			return attentionMsg{err: err}
		}
		titles := map[string]string{}
		projects, err := m.cl.ListProjects(m.ctx)
		if err != nil {
			return attentionMsg{err: err}
		}
		for _, p := range projects {
			sessions, err := m.cl.ListSessions(m.ctx, p.ID)
			if err != nil {
				return attentionMsg{err: err}
			}
			for _, s := range sessions {
				titles[s.ID] = s.Title
			}
		}
		return attentionMsg{snap: snap, titles: titles}
	}
}

// applyAttention stores a snapshot and signals sessions other than this one
// that newly need attention. The first snapshot is not a transition.
func (m *Model) applyAttention(snap attention.Snapshot) {
	before, had := m.attention, m.haveAttention
	m.attention, m.haveAttention = snap, true
	if !had || m.notifyMode == config.TUINotifyOff || m.notifyMode == "" || m.notifyOut == nil {
		return
	}
	var fresh []string
	for id, st := range snap.Sessions {
		if id != m.session.ID && st.NeedsAttention && !before.Sessions[id].NeedsAttention {
			fresh = append(fresh, id)
		}
	}
	if len(fresh) == 0 {
		return
	}
	sort.Strings(fresh)
	text := fmt.Sprintf("%s needs attention", m.sessionTitle(fresh[0]))
	if len(fresh) > 1 {
		text = fmt.Sprintf("%d sessions need attention", len(fresh))
	}
	_, _ = io.WriteString(m.notifyOut, attentionNotification(m.notifyMode, text))
}

func (m *Model) handleAttentionEvent(payload []byte) {
	var snap attention.Snapshot
	if json.Unmarshal(payload, &snap) == nil {
		m.applyAttention(snap)
	}
}

// missingAttentionTitles reports whether a flagged session has no known title.
func (m Model) missingAttentionTitles() bool {
	for id, st := range m.attention.Sessions {
		if _, ok := m.sessionTitles[id]; st.NeedsAttention && !ok && id != m.session.ID {
			return true
		}
	}
	return false
}

func (m Model) sessionTitle(id string) string {
	if id == m.session.ID {
		return m.session.Title
	}
	if t := m.sessionTitles[id]; t != "" {
		return t
	}
	return id
}

func (m Model) attentionCount() int {
	n := 0
	for _, st := range m.attention.Sessions {
		if st.NeedsAttention {
			n++
		}
	}
	return n
}

// overviewGroups are the states the overview lists, in order. Idle and
// resolved sessions need nothing, so they are left out.
var overviewGroups = []struct {
	state attention.State
	title string
}{
	{attention.StateWaitingOnYou, "Waiting on you"},
	{attention.StateReadyForReview, "Ready for review"},
	{attention.StateWorking, "Working"},
}

// overviewLines lists the sessions in one state, this one first, then by
// title. Sessions with reasons show them on a second line.
func (m Model) overviewLines(state attention.State) []string {
	var ids []string
	for id, st := range m.attention.Sessions {
		if st.State == state {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool {
		if (ids[i] == m.session.ID) != (ids[j] == m.session.ID) {
			return ids[i] == m.session.ID
		}
		return m.sessionTitle(ids[i]) < m.sessionTitle(ids[j])
	})
	lines := make([]string, 0, len(ids))
	for _, id := range ids {
		line := sanitizeText(m.sessionTitle(id), false)
		if id == m.session.ID {
			line += " (This session)"
		}
		if reasons := describeReasons(m.attention.Sessions[id].Reasons); reasons != "" {
			line += "\n    " + reasons
		}
		lines = append(lines, line)
	}
	return lines
}

func (m Model) renderAttentionModal(b *strings.Builder) {
	b.WriteString(orchStyle.Render("Needs Attention") + "\n")
	empty := true
	for _, g := range overviewGroups {
		lines := m.overviewLines(g.state)
		if len(lines) == 0 {
			continue
		}
		empty = false
		b.WriteString("\n" + orchStyle.Render(g.title) + "\n")
		for _, line := range lines {
			b.WriteString(quotaWarnStyle.Render("⚑ ") + line + "\n")
		}
	}
	if empty {
		b.WriteString("\nNothing needs your attention.\n")
	}
	b.WriteString("\n" + mutedStyle.Render("/resolve marks this session done • Open other sessions in the Web UI • Esc to close"))
}
