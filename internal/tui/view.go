package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func (m Model) View() string {
	if m.width <= 0 {
		return "Initialising Reeve TUI..."
	}

	topBar := m.renderTopBar()
	l := m.layout()

	mainBox := paneStyle
	if m.focus == focusPrompt && m.modal == modalNone {
		mainBox = paneFocusedStyle
	}
	mainPane := mainBox.Width(l.mainPaneW).Height(l.bodyH).MaxHeight(l.bodyH + 2).Render(m.viewport.View())

	body := mainPane
	if l.drawerW > 0 {
		dBox := paneStyle
		if m.focus == focusDrawer && m.modal == modalNone {
			dBox = paneFocusedStyle
		}
		drawerPane := dBox.Width(l.drawerW - 2).Height(l.bodyH).MaxHeight(l.bodyH + 2).Render(m.renderDrawer(l.drawerW-4, l.bodyH))
		body = lipgloss.JoinHorizontal(lipgloss.Top, mainPane, drawerPane)
	}

	promptBox := paneStyle
	if m.focus == focusPrompt && m.modal == modalNone {
		promptBox = paneFocusedStyle
	}
	promptPrefix := "> "
	if m.spinning() {
		promptPrefix = m.spinner.View() + " "
	}
	promptBar := promptBox.Width(m.width - 2).Render(promptPrefix + m.promptInput.View())

	footer := m.renderFooter()

	view := lipgloss.JoinVertical(lipgloss.Left, topBar, body, promptBar, footer)
	if m.modal != modalNone {
		return m.renderModalOverlay(view)
	}
	return view
}

func (m Model) renderTopBar() string {
	title := badgeStyle.Render("REEVE")
	projName := m.project.Name
	model := m.session.OrchestratorModel
	if model == "" {
		model = m.orchestratorDefaultModel(m.session.OrchestratorAgent)
	}
	orchBadge := orchStyle.Render("orch:" + m.session.OrchestratorAgent + "/" + model)
	pendingBadge := ""
	if len(m.merges) > 0 {
		pendingBadge = quotaWarnStyle.Render(fmt.Sprintf("[%d pending merge]", len(m.merges)))
	}

	left := fmt.Sprintf("%s %s  %s %s", title, projName, orchBadge, pendingBadge)

	var pills []string
	for _, ps := range m.quotas {
		pills = append(pills, formatQuotaPill(ps))
	}
	quotaStrip := strings.Join(pills, mutedStyle.Render("│"))
	if quotaStrip == "" {
		quotaStrip = mutedStyle.Render("no quota pools")
	}

	line1 := headerBarStyle.Width(m.width).Render(left + "\n" + quotaStrip)
	return line1
}

func formatQuotaPill(ps quota.PoolStatus) string {
	switch ps.Pool.PlanType {
	case config.PlanSub5h7d:
		w5 := ps.Windows["5h"]
		tokStr := formatCompactTokens(w5.Usage.TotalTokens)
		resetStr := ""
		if w5.ResetsInSec != nil && *w5.ResetsInSec > 0 {
			resetStr = " ↻" + formatShortDuration(time.Duration(*w5.ResetsInSec)*time.Second)
		}
		pctStr := ""
		style := quotaOKStyle
		if w5.UtilizationPct != nil {
			pct := *w5.UtilizationPct
			pctStr = fmt.Sprintf(" %.0f%%", pct)
			if pct >= 85 {
				style = quotaCritStyle
			} else if pct >= 60 {
				style = quotaWarnStyle
			}
		}
		return style.Render(fmt.Sprintf("%s %s%s%s", ps.Pool.ID, tokStr, pctStr, resetStr))

	case config.PlanSubShared:
		// Workspace shared-quota plans never display consumer 5h/7d reset timers.
		ws := ps.Windows["shared"]
		return quotaOKStyle.Render(fmt.Sprintf("%s %s (shared)", ps.Pool.ID, formatCompactTokens(ws.Usage.TotalTokens)))

	case config.PlanLocal:
		wl := ps.Windows["local"]
		slotStr := "local"
		if wl.UtilizationPct != nil {
			slotStr = fmt.Sprintf("%.0f%% slots", *wl.UtilizationPct)
		}
		return quotaOKStyle.Render(fmt.Sprintf("%s %s (%s)", ps.Pool.ID, formatCompactTokens(wl.Usage.TotalTokens), slotStr))

	default:
		w24 := ps.Windows["24h"]
		return quotaOKStyle.Render(fmt.Sprintf("%s %s", ps.Pool.ID, formatCompactTokens(w24.Usage.TotalTokens)))
	}
}

func (m *Model) rebuildViewport() {
	var b strings.Builder
	wrapW := max(24, m.viewport.Width-2)

	for _, item := range m.transcript {
		switch item.Role {
		case "user":
			b.WriteString(userStyle.Render("You") + "\n")
			b.WriteString(wrapText(item.Text, wrapW) + "\n\n")
		case "assistant":
			identity := m.runLabels[item.RunID]
			label := "Agent output"
			switch identity.Role {
			case store.RoleOrchestrator:
				label = "Orchestrator (" + identity.Agent + ")"
			case store.RoleWorker:
				label = "Worker (" + identity.Agent + ")"
			case store.RoleModelCall:
				label = "Model call (" + identity.Agent + ")"
			}
			b.WriteString(orchStyle.Render(label) + "\n")
			b.WriteString(wrapText(item.Text, wrapW) + "\n\n")
		case "tool":
			b.WriteString(toolStyle.Render("  [tool] "+truncateLine(item.Text, wrapW-10)) + "\n")
		case "handoff":
			b.WriteString(okStyle.Render(wrapText("  [handoff] "+item.Text, wrapW)) + "\n\n")
		case "error":
			b.WriteString(errStyle.Render("Error: "+item.Text) + "\n\n")
		default:
			b.WriteString(mutedStyle.Render(wrapText(item.Text, wrapW)) + "\n\n")
		}
	}
	m.viewport.SetContent(strings.TrimRight(b.String(), "\n"))
}

// drawerItem is one selectable block of drawer lines.
type drawerItem []string

func (m Model) renderDrawer(width, height int) string {
	tabs := []struct {
		t     drawerTab
		label string
	}{
		{tabWorktrees, "1:Worktrees"},
		{tabMemory, "2:Memory"},
		{tabQuotas, "3:Quotas"},
	}
	var tabParts []string
	for _, tb := range tabs {
		if m.drawerTab == tb.t {
			tabParts = append(tabParts, tabActiveStyle.Render(tb.label))
		} else {
			tabParts = append(tabParts, tabInactiveStyle.Render(tb.label))
		}
	}
	header := []string{
		strings.Join(tabParts, "  "),
		mutedStyle.Render(strings.Repeat("─", max(10, width))),
	}

	var items []drawerItem
	var footer []string
	sel := m.selected
	switch m.drawerTab {
	case tabWorktrees:
		items, footer = m.worktreeItems(width)
	case tabMemory:
		items, footer = m.memoryItems(width)
	case tabQuotas:
		items = m.quotaItems(width)
		sel = m.selected + 1 // item 0 is the agents/models summary
	}

	lines := append([]string{}, header...)
	lines = append(lines, windowDrawerItems(items, sel, height-len(header)-len(footer), width)...)
	lines = append(lines, footer...)
	if len(lines) > height {
		lines = lines[:height]
	}
	return strings.Join(lines, "\n")
}

// windowDrawerItems returns the lines of the items that fit in avail lines,
// scrolled so the selected item is visible, with "↑ N more" / "↓ N more"
// indicators when items are hidden.
func windowDrawerItems(items []drawerItem, sel, avail, width int) []string {
	if len(items) == 0 || avail <= 0 {
		return nil
	}
	total := 0
	for _, it := range items {
		total += len(it)
	}
	if total <= avail {
		var out []string
		for _, it := range items {
			out = append(out, it...)
		}
		return out
	}

	sel = min(max(sel, 0), len(items)-1)
	room := max(1, avail-2) // reserve lines for the scroll indicators
	start := 0
	used := 0
	for i := start; i <= sel; i++ {
		used += len(items[i])
	}
	for used > room && start < sel {
		used -= len(items[start])
		start++
	}
	end := sel + 1
	for end < len(items) && used+len(items[end]) <= room {
		used += len(items[end])
		end++
	}

	var out []string
	if start > 0 {
		out = append(out, mutedStyle.Render(truncateLine(fmt.Sprintf("  ↑ %d more", start), width)))
	}
	for _, it := range items[start:end] {
		out = append(out, it...)
	}
	if hidden := len(items) - end; hidden > 0 {
		out = append(out, mutedStyle.Render(truncateLine(fmt.Sprintf("  ↓ %d more", hidden), width)))
	}
	if len(out) > avail {
		out = out[:avail]
	}
	return out
}

func (m Model) rowLines(selected bool, text string, width int) string {
	marker := "  "
	if selected {
		marker = "▸ "
	}
	line := truncateLine(marker+text, width)
	if selected {
		return selectedRowStyle.Render(line)
	}
	return line
}

func (m Model) worktreeItems(width int) ([]drawerItem, []string) {
	var items []drawerItem
	focused := m.focus == focusDrawer
	if len(m.workspaces) == 0 {
		items = append(items, drawerItem{mutedStyle.Render("No worktrees yet.")})
	}
	for i, ws := range m.workspaces {
		lock := ""
		if ws.LockRunID != "" {
			lock = " [locked]"
		}
		items = append(items, drawerItem{
			m.rowLines(focused && m.selected == i, fmt.Sprintf("%s (%s)%s", ws.Name, ws.Status, lock), width),
			mutedStyle.Render(truncateLine("   branch: "+ws.Branch, width)),
		})
	}
	for j, pm := range m.merges {
		idx := len(m.workspaces) + j
		it := drawerItem{}
		if j == 0 {
			it = append(it, "", quotaWarnStyle.Render("Pending Merges"))
		}
		it = append(it, m.rowLines(focused && m.selected == idx, fmt.Sprintf("%s (%s)", pm.ID, pm.Strategy), width))
		items = append(items, it)
	}
	footer := []string{"", mutedStyle.Render(truncateLine("Keys: [d]iff [h]andoff [a]pprove [x]reject", width))}
	return items, footer
}

func (m Model) memoryItems(width int) ([]drawerItem, []string) {
	if len(m.memory) == 0 {
		return []drawerItem{{
			mutedStyle.Render("No project memory entries yet."),
			mutedStyle.Render(truncateLine("Use /memory put <key> <kind> <text>", width)),
		}}, nil
	}
	var items []drawerItem
	focused := m.focus == focusDrawer
	for i, e := range m.memory {
		statusTag := "canon"
		if e.Status == store.MemoryStatusDraft {
			statusTag = "DRAFT"
		}
		items = append(items, drawerItem{
			m.rowLines(focused && m.selected == i, fmt.Sprintf("[%s/%s] %s", statusTag, e.Kind, e.TopicKey), width),
			mutedStyle.Render(truncateLine("   "+e.AuthorAgent+": "+e.Content, width)),
		})
	}
	return items, []string{"", mutedStyle.Render(truncateLine("Keys: [p]romote draft  [x] archive", width))}
}

func (m Model) quotaItems(width int) []drawerItem {
	summary := drawerItem{orchStyle.Render("CLI Agents")}
	for _, a := range m.agents {
		state := okStyle.Render("ok")
		if !a.Installed {
			state = errStyle.Render("missing")
		}
		summary = append(summary, fmt.Sprintf("  %-10s %s (%s)", a.AgentID, state, a.Pool))
	}
	if len(m.models) > 0 {
		summary = append(summary, "", orchStyle.Render("Delegatable Models"))
		for _, md := range m.models {
			summary = append(summary, truncateLine(fmt.Sprintf("  %s -> %s (%s)", md.Alias, md.Model, md.Kind), width))
		}
	}
	summary = append(summary, "", orchStyle.Render("Quota Pools"))
	items := []drawerItem{summary}
	for _, ps := range m.quotas {
		it := drawerItem{truncateLine(fmt.Sprintf("  %s [%s]", ps.Pool.DisplayName, ps.Pool.PlanType), width)}
		for _, wk := range []string{"5h", "7d", "shared", "local", "24h"} {
			ws, ok := ps.Windows[wk]
			if !ok {
				continue
			}
			resetStr := "-"
			if ws.ResetsInSec != nil && *ws.ResetsInSec > 0 {
				resetStr = formatShortDuration(time.Duration(*ws.ResetsInSec) * time.Second)
			}
			line := fmt.Sprintf("    %s: %s tok  ↻%s (%s)", wk, formatCompactTokens(ws.Usage.TotalTokens), resetStr, ws.Source)
			it = append(it, mutedStyle.Render(truncateLine(line, width)))
		}
		items = append(items, it)
	}
	return items
}

func (m Model) renderModalOverlay(_ string) string {
	var content strings.Builder
	switch m.modal {
	case modalOrchestrator:
		if m.orchestratorEditingModel {
			agent := m.modalChoices[m.modalChoiceIdx]
			content.WriteString(orchStyle.Render("Model for "+agent) + "\n\n")
			content.WriteString(m.orchestratorModelInput.View() + "\n\n")
			if len(m.agentHealth(agent).ModelChoices) > 0 {
				content.WriteString(mutedStyle.Render("Tab cycles suggested models") + "\n")
			}
			content.WriteString(mutedStyle.Render("Type a model ID or leave blank for the default") + "\n")
			content.WriteString(mutedStyle.Render("Enter to apply • Esc to cancel"))
			break
		}
		content.WriteString(orchStyle.Render("Switch Primary Orchestrator") + "\n\n")
		for i, c := range m.modalChoices {
			prefix := "  "
			if i == m.modalChoiceIdx {
				prefix = "▸ "
				content.WriteString(selectedRowStyle.Render(prefix+c) + "\n")
			} else {
				content.WriteString(prefix + c + "\n")
			}
		}
		content.WriteString("\n" + mutedStyle.Render("Enter to choose a model • Esc to cancel"))

	case modalHandoff:
		wsName := ""
		if m.handoffWS != nil {
			wsName = m.handoffWS.Name
		}
		content.WriteString(orchStyle.Render("Hand Off Worktree: "+wsName) + "\n\n")
		if m.handoffSelecting {
			content.WriteString("Select incoming agent:\n")
			for i, c := range m.modalChoices {
				prefix := "  "
				if i == m.modalChoiceIdx {
					prefix = "▸ "
					content.WriteString(selectedRowStyle.Render(prefix+c) + "\n")
				} else {
					content.WriteString(prefix + c + "\n")
				}
			}
			content.WriteString("\n" + mutedStyle.Render("Enter to continue • Esc to cancel"))
		} else {
			toAgent := m.modalChoices[m.modalChoiceIdx]
			content.WriteString(fmt.Sprintf("Target agent: %s\n\n", selectedRowStyle.Render(toAgent)))
			content.WriteString("Handoff instruction:\n")
			content.WriteString(m.handoffInput.View() + "\n\n")
			content.WriteString(mutedStyle.Render("Enter to start handoff • Esc to cancel"))
		}
	}

	box := modalStyle.Render(content.String())
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box)
}

// renderFooter renders two lines: a status line (confirmation prompt, quit
// guard, pending operations, error or notice) and the keybinding hints, which
// stay visible regardless of status.
func (m Model) renderFooter() string {
	w := max(10, m.width-2)
	var status string
	switch {
	case m.confirm != nil:
		status = quotaWarnStyle.Render(truncateLine(m.confirm.prompt+" Press y to confirm, any other key cancels.", w))
	case m.quitArmed:
		status = quotaWarnStyle.Render(truncateLine(m.statusMsg, w))
	case m.pendingOps > 0:
		label := m.pendingLabel
		if m.pendingOps > 1 {
			label = fmt.Sprintf("%s (+%d more)", label, m.pendingOps-1)
		}
		status = footerStyle.Render(truncateLine(m.spinner.View()+" Working: "+label, w))
	case m.lastErr != "":
		status = errStyle.Padding(0, 1).Render(truncateLine("Err: "+m.lastErr, w))
	case m.statusMsg != "":
		status = footerStyle.Render(truncateLine(m.statusMsg, w))
	}

	hints := "Ctrl+O switch orch │ Ctrl+B drawer │ Tab focus │ PgUp/PgDn scroll │ Ctrl+Q quit"
	if m.busy {
		hints = "Esc/Ctrl+X cancel run │ " + hints
	}
	return status + "\n" + footerStyle.Render(truncateLine(hints, w))
}

func formatCompactTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatShortDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	if d >= 24*time.Hour {
		days := d / (24 * time.Hour)
		hrs := (d % (24 * time.Hour)) / time.Hour
		return fmt.Sprintf("%dd%dh", days, hrs)
	}
	if d >= time.Hour {
		hrs := d / time.Hour
		mins := (d % time.Hour) / time.Minute
		return fmt.Sprintf("%dh%02dm", hrs, mins)
	}
	return fmt.Sprintf("%dm", max(1, int(d/time.Minute)))
}

// truncateLine flattens newlines and truncates s to at most maxWidth display
// cells, appending "…" when shortened. It is rune and wide-character safe.
func truncateLine(s string, maxWidth int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if maxWidth <= 3 || lipgloss.Width(s) <= maxWidth {
		return s
	}
	head, _ := splitAtWidth(s, maxWidth-1)
	return head + "…"
}

// splitAtWidth splits s at the last rune boundary that keeps the head within
// width display cells. The head always contains at least one rune when s is
// non-empty, so callers make progress.
func splitAtWidth(s string, width int) (string, string) {
	used := 0
	for i, r := range s {
		rw := lipgloss.Width(string(r))
		if used+rw > width && i > 0 {
			return s[:i], s[i:]
		}
		used += rw
	}
	return s, ""
}

// wrapText word-wraps s to width display cells, hard-breaking words that are
// longer than a full line.
func wrapText(s string, width int) string {
	if width <= 10 {
		return s
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		if lipgloss.Width(para) <= width {
			out = append(out, para)
			continue
		}
		words := strings.Fields(para)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		line, lineW := "", 0
		for _, w := range words {
			ww := lipgloss.Width(w)
			if lineW > 0 && lineW+1+ww <= width {
				line += " " + w
				lineW += 1 + ww
				continue
			}
			if lineW > 0 {
				out = append(out, line)
			}
			for ww > width {
				var head string
				head, w = splitAtWidth(w, width)
				out = append(out, head)
				ww = lipgloss.Width(w)
			}
			line, lineW = w, ww
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
