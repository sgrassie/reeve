// Package notify tells the user, outside Reeve's own UIs, when a session
// starts waiting on them or becomes ready for review.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/config"
)

// Event is one notification. It is also the JSON sent to a command or webhook.
type Event struct {
	SessionID string             `json:"session_id"`
	ProjectID string             `json:"project_id,omitempty"`
	Title     string             `json:"title,omitempty"`
	State     attention.State    `json:"state"`
	Reasons   []attention.Reason `json:"reasons,omitempty"`
	// Message is the human-readable text, filled in before sending.
	Message string    `json:"message,omitempty"`
	At      time.Time `json:"at,omitempty"`
}

// notifying are the states worth interrupting the user for.
var notifying = []attention.State{attention.StateWaitingOnYou, attention.StateReadyForReview}

// Transitions lists the sessions that entered a notifying state between two
// snapshots, ordered by session ID. A session staying in one state is not a
// transition, so a steady state never repeats a notification.
func Transitions(before, after attention.Snapshot) []Event {
	var out []Event
	for id, now := range after.Sessions {
		if !slices.Contains(notifying, now.State) || before.Sessions[id].State == now.State {
			continue
		}
		out = append(out, Event{SessionID: id, State: now.State, Reasons: now.Reasons})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out
}

var reasonText = map[attention.Reason]string{
	attention.DecisionOpen: "a question needs your answer",
	attention.RunFailed:    "a run failed",
	attention.RateLimited:  "its quota limit was reached",
	attention.PendingMerge: "a merge awaits your approval",
	attention.PRReady:      "its pull request checks passed",
}

// Text is a one-line description such as "Fix login is waiting on you: a run failed".
func (e Event) Text() string {
	name := e.Title
	if name == "" {
		name = e.SessionID
	}
	state := "is ready for review"
	if e.State == attention.StateWaitingOnYou {
		state = "is waiting on you"
	}
	var why []string
	for _, r := range e.Reasons {
		if t, ok := reasonText[r]; ok && e.State == attention.StateWaitingOnYou {
			why = append(why, t)
		}
	}
	if len(why) == 0 {
		return name + " " + state
	}
	return name + " " + state + ": " + strings.Join(why, ", ")
}

// Notifier sends one event somewhere.
type Notifier interface {
	Notify(ctx context.Context, e Event) error
}

// Multi sends to every notifier and joins their errors.
type Multi []Notifier

func (m Multi) Notify(ctx context.Context, e Event) error {
	var errs []error
	for _, n := range m {
		if err := n.Notify(ctx, e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Runner runs a program with arguments and optional stdin.
type Runner func(ctx context.Context, name string, args []string, stdin []byte) error

func execRunner(ctx context.Context, name string, args []string, stdin []byte) error {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// OSNotifier shows a desktop notification. The text travels as program
// arguments, never inside a script, so titles cannot inject commands.
type OSNotifier struct {
	GOOS string
	Run  Runner
}

func (n OSNotifier) Notify(ctx context.Context, e Event) error {
	run := n.Run
	if run == nil {
		run = execRunner
	}
	switch n.GOOS {
	case "darwin":
		return run(ctx, "osascript", []string{
			"-e", "on run argv",
			"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
			"-e", "end run",
			"Reeve", e.Text(),
		}, nil)
	case "linux":
		return run(ctx, "notify-send", []string{"--app-name=Reeve", "--", "Reeve", e.Text()}, nil)
	default:
		return fmt.Errorf("desktop notifications are not supported on %s", n.GOOS)
	}
}

// CommandNotifier runs a program with the event as JSON on stdin.
type CommandNotifier struct {
	Path string
	Run  Runner
}

func (n CommandNotifier) Notify(ctx context.Context, e Event) error {
	run := n.Run
	if run == nil {
		run = execRunner
	}
	body, err := json.Marshal(withMessage(e))
	if err != nil {
		return err
	}
	return run(ctx, n.Path, nil, body)
}

// WebhookNotifier POSTs the event as JSON.
type WebhookNotifier struct {
	URL    string
	Client *http.Client
}

func (n WebhookNotifier) Notify(ctx context.Context, e Event) error {
	body, err := json.Marshal(withMessage(e))
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := n.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("notify webhook: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("notify webhook: %s", resp.Status)
	}
	return nil
}

func withMessage(e Event) Event {
	if e.Message == "" {
		e.Message = e.Text()
	}
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	return e
}

// FromConfig builds the notifiers the config turns on, or nil when none is.
func FromConfig(cfg config.NotifyConfig, goos, home string) Notifier {
	var m Multi
	if cfg.OS {
		m = append(m, OSNotifier{GOOS: goos})
	}
	if cfg.Command != "" {
		path := cfg.Command
		if rest, ok := strings.CutPrefix(path, "~/"); ok && home != "" {
			path = filepath.Join(home, rest)
		}
		m = append(m, CommandNotifier{Path: path})
	}
	if cfg.Webhook != "" {
		m = append(m, WebhookNotifier{URL: cfg.Webhook, Client: &http.Client{Timeout: 10 * time.Second}})
	}
	if len(m) == 0 {
		return nil
	}
	return m
}
