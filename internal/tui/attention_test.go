package tui

import (
	"bytes"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/events"
)

func TestAttentionNotificationSequences(t *testing.T) {
	if got := attentionNotification(config.TUINotifyOff, "x"); got != "" {
		t.Fatalf("off = %q", got)
	}
	if got := attentionNotification(config.TUINotifyBell, "x"); got != "\a" {
		t.Fatalf("bell = %q", got)
	}
	// Control characters in titles must not end the OSC sequence early.
	if got := attentionNotification(config.TUINotifyOSC9, "Fix\x07 bug\x1b]"); got != "\x1b]9;Reeve: Fix bug]\x07" {
		t.Fatalf("osc9 = %q", got)
	}
	// C1 controls (8-bit ST and OSC) are stripped too.
	if got := attentionNotification(config.TUINotifyOSC9, "a\u009cb\u009dc"); got != "\x1b]9;Reeve: abc\x07" {
		t.Fatalf("osc9 with C1 = %q", got)
	}
}

func attentionEvent(snap attention.Snapshot) events.Envelope {
	return events.Envelope{Type: "attention.changed", Payload: snap}
}

func flagged(reasons ...attention.Reason) attention.Status {
	return attention.Status{NeedsAttention: len(reasons) > 0, Reasons: reasons}
}

func TestTUIShowsAttentionBadgeAndList(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	m.sessionTitles = map[string]string{"other": "Write docs"}
	m.handleSSEEvent(attentionEvent(attention.Snapshot{
		Sessions: map[string]attention.Status{
			m.session.ID: flagged(attention.RunFailed),
			"other":      flagged(attention.PendingMerge, attention.RateLimited),
			"quiet":      flagged(),
		},
	}))

	if view := m.View(); !strings.Contains(view, "⚑ 2") {
		t.Fatalf("missing attention badge:\n%s", view)
	}
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlG})
	m = updated.(Model)
	view := m.View()
	for _, want := range []string{"Needs Attention", "Write docs", "Merge awaiting approval, quota limit reached", "This session", "Run failed"} {
		if !strings.Contains(view, want) {
			t.Fatalf("attention list missing %q:\n%s", want, view)
		}
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if strings.Contains(m.View(), "Needs Attention") {
		t.Fatal("Esc should close the attention list")
	}
}

func TestTUIAttentionListWhenNothingIsFlagged(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlG})
	m = updated.(Model)
	if view := m.View(); !strings.Contains(view, "Nothing needs your attention") {
		t.Fatalf("empty list:\n%s", view)
	}
}

func TestTUINotifiesOnlyForOtherSessionsNewlyFlagged(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	var out bytes.Buffer
	m.notifyMode = config.TUINotifyBell
	m.notifyOut = &out

	m.handleSSEEvent(attentionEvent(attention.Snapshot{Sessions: map[string]attention.Status{"other": flagged(attention.RunFailed)}}))
	if out.Len() != 0 {
		t.Fatal("the first snapshot is not a transition")
	}
	m.handleSSEEvent(attentionEvent(attention.Snapshot{Sessions: map[string]attention.Status{
		"other":      flagged(attention.RunFailed),
		m.session.ID: flagged(attention.RunFailed),
	}}))
	if out.Len() != 0 {
		t.Fatalf("own session or unchanged sessions notified: %q", out.String())
	}
	m.handleSSEEvent(attentionEvent(attention.Snapshot{Sessions: map[string]attention.Status{
		"other":      flagged(attention.RunFailed),
		"third":      flagged(attention.PendingMerge),
		m.session.ID: flagged(attention.RunFailed),
	}}))
	if out.String() != "\a" {
		t.Fatalf("notification = %q", out.String())
	}
}
