package tui

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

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

// flagged builds a status with the state the daemon would derive for it.
func flagged(reasons ...attention.Reason) attention.Status {
	state := attention.StateIdle
	switch {
	case slices.Contains(reasons, attention.RunFailed) || slices.Contains(reasons, attention.RateLimited):
		state = attention.StateWaitingOnYou
	case slices.Contains(reasons, attention.PendingMerge):
		state = attention.StateReadyForReview
	}
	return attention.Status{NeedsAttention: len(reasons) > 0, Reasons: reasons, State: state}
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

func TestTUIOverviewGroupsSessionsByState(t *testing.T) {
	m, _ := setupTestTUI(t)
	defer m.cancel()
	m.sessionTitles = map[string]string{"failed": "Fix login", "review": "Add docs", "busy": "Refactor auth", "done": "Old work", "quiet": "Idle chat"}
	m.handleSSEEvent(attentionEvent(attention.Snapshot{
		Sessions: map[string]attention.Status{
			"failed": {NeedsAttention: true, Reasons: []attention.Reason{attention.RunFailed}, State: attention.StateWaitingOnYou},
			"review": {NeedsAttention: true, Reasons: []attention.Reason{attention.PendingMerge}, State: attention.StateReadyForReview},
			"busy":   {Reasons: []attention.Reason{}, State: attention.StateWorking},
			"done":   {Reasons: []attention.Reason{}, State: attention.StateResolved},
			"quiet":  {Reasons: []attention.Reason{}, State: attention.StateIdle},
		},
	}))
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlG})
	view := updated.(Model).View()

	order := []string{"Waiting on you", "Fix login", "Ready for review", "Add docs", "Working", "Refactor auth"}
	last := -1
	for _, want := range order {
		i := strings.Index(view, want)
		if i < 0 {
			t.Fatalf("overview missing %q:\n%s", want, view)
		}
		if i < last {
			t.Fatalf("%q is out of order:\n%s", want, view)
		}
		last = i
	}
	for _, hidden := range []string{"Old work", "Idle chat"} {
		if strings.Contains(view, hidden) {
			t.Fatalf("overview lists %q, which needs nothing:\n%s", hidden, view)
		}
	}
}

func TestTUIResolveAndReopenThisSession(t *testing.T) {
	m, st := setupTestTUI(t)
	defer m.cancel()

	u, cmd := m.executeSlashCommand("/resolve")
	m = runCmd(t, u.(Model), cmd)
	if got, _ := st.GetSession(context.Background(), m.session.ID); !got.Resolved {
		t.Fatal("/resolve did not resolve the session")
	}

	u, cmd = m.executeSlashCommand("/reopen")
	m = runCmd(t, u.(Model), cmd)
	if got, _ := st.GetSession(context.Background(), m.session.ID); got.Resolved {
		t.Fatal("/reopen did not reopen the session")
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

func TestTUISnoozeAndPause(t *testing.T) {
	m, st := setupTestTUI(t)
	defer m.cancel()
	ctx := context.Background()

	u, cmd := m.executeSlashCommand("/snooze 2h")
	m = runCmd(t, u.(Model), cmd)
	got, _ := st.GetSession(ctx, m.session.ID)
	if got.SnoozedUntil == nil || time.Until(*got.SnoozedUntil) < time.Hour {
		t.Fatalf("/snooze 2h did not snooze the session: %+v", got.SnoozedUntil)
	}

	u, cmd = m.executeSlashCommand("/unsnooze")
	m = runCmd(t, u.(Model), cmd)
	if got, _ := st.GetSession(ctx, m.session.ID); got.SnoozedUntil != nil {
		t.Fatal("/unsnooze did not clear the snooze")
	}

	u, _ = m.executeSlashCommand("/snooze soon")
	if view := u.(Model).View(); !strings.Contains(view, "Usage: /snooze") {
		t.Fatalf("bad duration gave no usage:\n%s", view)
	}

	u, cmd = m.executeSlashCommand("/pause")
	m = runCmd(t, u.(Model), cmd)
	if p, _ := st.GetProject(ctx, m.project.ID); !p.Paused {
		t.Fatal("/pause did not pause the project")
	}
	u, cmd = m.executeSlashCommand("/resume")
	m = runCmd(t, u.(Model), cmd)
	if p, _ := st.GetProject(ctx, m.project.ID); p.Paused {
		t.Fatal("/resume did not resume the project")
	}
}
