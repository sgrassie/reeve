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

	drawerW := 0
	if m.showDrawer && m.width >= 90 {
		drawerW = max(36, m.width/3)
	}
	mainW := max(30, m.width-drawerW-2)
	bodyH := max(8, m.height-9)

	mainBox := paneStyle
	if m.focus == focusPrompt && m.modal == modalNone {
		mainBox = paneFocusedStyle
	}
	mainPane := mainBox.Width(mainW).Height(bodyH + 2).Render(m.viewport.View())

	body := mainPane
	if drawerW > 0 {
		dBox := paneStyle
		if m.focus == focusDrawer && m.modal == modalNone {
			dBox = paneFocusedStyle
		}
		drawerPane := dBox.Width(drawerW - 2).Height(bodyH + 2).MaxHeight(bodyH + 4).Render(m.renderDrawer(drawerW-6, bodyH))
		body = lipgloss.JoinHorizontal(lipgloss.Top, mainPane, drawerPane)
	}

	promptBox := paneStyle
	if m.focus == focusPrompt && m.modal == modalNone {
		promptBox = paneFocusedStyle
	}
	promptPrefix := "> "
	if m.busy {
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
	header := strings.Join(tabParts, "  ")

	var body strings.Builder
	body.WriteString(header + "\n")
	body.WriteString(mutedStyle.Render(strings.Repeat("─", max(10, width))) + "\n")

	switch m.drawerTab {
	case tabWorktrees:
		body.WriteString(m.renderWorktreesTab(width))
	case tabMemory:
		body.WriteString(m.renderMemoryTab(width))
	case tabQuotas:
		body.WriteString(m.renderQuotasTab(width))
	}

	lines := strings.Split(body.String(), "\n")
	if len(lines) > height {
		lines = lines[:height]
	}
	return strings.Join(lines, "\n")
}

func (m Model) renderWorktreesTab(width int) string {
	var b strings.Builder
	if len(m.workspaces) == 0 {
		b.WriteString(mutedStyle.Render("No worktrees yet.") + "\n")
	}
	for i, ws := range m.workspaces {
		marker := "  "
		if m.focus == focusDrawer && m.selected == i {
			marker = "▸ "
		}
		lock := ""
		if ws.LockRunID != "" {
			lock = " [locked]"
		}
		line := fmt.Sprintf("%s%s (%s)%s", marker, ws.Name, ws.Status, lock)
		line = truncateLine(line, width)
		if m.focus == focusDrawer && m.selected == i {
			b.WriteString(selectedRowStyle.Render(line) + "\n")
		} else {
			b.WriteString(line + "\n")
		}
		b.WriteString(mutedStyle.Render(truncateLine("   branch: "+ws.Branch, width)) + "\n")
	}

	if len(m.merges) > 0 {
		b.WriteString("\n" + quotaWarnStyle.Render("Pending Merges") + "\n")
		for j, pm := range m.merges {
			idx := len(m.workspaces) + j
			marker := "  "
			if m.focus == focusDrawer && m.selected == idx {
				marker = "▸ "
			}
			line := truncateLine(fmt.Sprintf("%s%s (%s)", marker, pm.ID, pm.Strategy), width)
			if m.focus == focusDrawer && m.selected == idx {
				b.WriteString(selectedRowStyle.Render(line) + "\n")
			} else {
				b.WriteString(line + "\n")
			}
		}
	}

	b.WriteString("\n" + mutedStyle.Render(truncateLine("Keys: [d]iff [h]andoff [a]pprove [x]reject", width)))
	return b.String()
}

func (m Model) renderMemoryTab(width int) string {
	var b strings.Builder
	if len(m.memory) == 0 {
		b.WriteString(mutedStyle.Render("No project memory entries yet.\nUse /memory put <key> <kind> <text>") + "\n")
		return b.String()
	}
	for i, e := range m.memory {
		marker := "  "
		if m.focus == focusDrawer && m.selected == i {
			marker = "▸ "
		}
		statusTag := "canon"
		if e.Status == store.MemoryStatusDraft {
			statusTag = "DRAFT"
		}
		head := truncateLine(fmt.Sprintf("%s[%s/%s] %s", marker, statusTag, e.Kind, e.TopicKey), width)
		if m.focus == focusDrawer && m.selected == i {
			b.WriteString(selectedRowStyle.Render(head) + "\n")
		} else {
			b.WriteString(head + "\n")
		}
		b.WriteString(mutedStyle.Render(truncateLine("   "+e.AuthorAgent+": "+e.Content, width)) + "\n")
	}
	b.WriteString("\n" + mutedStyle.Render("Keys: [p]romote draft  [x] archive"))
	return b.String()
}

func (m Model) renderQuotasTab(width int) string {
	var b strings.Builder
	b.WriteString(orchStyle.Render("CLI Agents") + "\n")
	for _, a := range m.agents {
		state := okStyle.Render("ok")
		if !a.Installed {
			state = errStyle.Render("missing")
		}
		b.WriteString(fmt.Sprintf("  %-10s %s (%s)\n", a.AgentID, state, a.Pool))
	}
	if len(m.models) > 0 {
		b.WriteString("\n" + orchStyle.Render("Delegatable Models") + "\n")
		for _, md := range m.models {
			b.WriteString(truncateLine(fmt.Sprintf("  %s -> %s (%s)", md.Alias, md.Model, md.Kind), width) + "\n")
		}
	}
	b.WriteString("\n" + orchStyle.Render("Quota Pools") + "\n")
	for _, ps := range m.quotas {
		b.WriteString(truncateLine(fmt.Sprintf("  %s [%s]", ps.Pool.DisplayName, ps.Pool.PlanType), width) + "\n")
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
			b.WriteString(mutedStyle.Render(truncateLine(line, width)) + "\n")
		}
	}
	return b.String()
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

func (m Model) renderFooter() string {
	hints := "Ctrl+O switch orch │ Ctrl+B drawer │ Tab focus │ PgUp/PgDn scroll │ Ctrl+Q quit"
	if m.lastErr != "" {
		return errStyle.Render("Err: " + truncateLine(m.lastErr, m.width-6))
	}
	if m.statusMsg != "" {
		return footerStyle.Render(truncateLine(m.statusMsg+"  │  "+hints, m.width-2))
	}
	return footerStyle.Render(truncateLine(hints, m.width-2))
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

func truncateLine(s string, maxLen int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if maxLen <= 3 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen-1] + "…"
}

func wrapText(s string, width int) string {
	if width <= 10 {
		return s
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		if len(para) <= width {
			out = append(out, para)
			continue
		}
		words := strings.Fields(para)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		line := words[0]
		for _, w := range words[1:] {
			if len(line)+1+len(w) > width {
				out = append(out, line)
				line = w
			} else {
				line += " " + w
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
