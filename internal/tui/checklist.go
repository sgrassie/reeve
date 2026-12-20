package tui

import (
	"fmt"
	"strings"

	"github.com/stuart/reeve/internal/store"
)

var stepMarks = map[string]string{store.StepDone: "✓", store.StepActive: "✱", store.StepPending: "○"}

// checklistBadge is the top-bar progress, such as " ☑ 2/5 Run tests".
func (m Model) checklistBadge() string {
	if m.checklist == nil {
		return ""
	}
	done, total := m.checklist.Progress()
	badge := fmt.Sprintf(" ☑ %d/%d", done, total)
	if cur := m.checklist.Current(); cur != "" {
		badge += " " + sanitizeText(cur, false)
	}
	return mutedStyle.Render(badge)
}

// checklistText renders the whole checklist for the transcript.
func checklistText(c *store.Checklist) string {
	if c == nil {
		return "The orchestrator has not posted a progress checklist in this session."
	}
	var b strings.Builder
	title := c.Title
	if title == "" {
		title = "Progress"
	}
	b.WriteString(sanitizeText(title, false))
	for _, s := range c.Steps {
		fmt.Fprintf(&b, "\n  %s %s", stepMarks[s.Status], sanitizeText(s.Text, false))
	}
	return b.String()
}
