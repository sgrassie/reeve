package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/config"
)

func st(state attention.State, reasons ...attention.Reason) attention.Status {
	return attention.Status{NeedsAttention: len(reasons) > 0, Reasons: reasons, State: state}
}

func TestTransitionsFireOnlyOnEnteringANotifyingState(t *testing.T) {
	before := attention.Snapshot{Sessions: map[string]attention.Status{
		"working":      st(attention.StateWorking),
		"stillWaits":   st(attention.StateWaitingOnYou, attention.RunFailed),
		"toResolved":   st(attention.StateWorking),
		"reviewToWait": st(attention.StateReadyForReview, attention.PendingMerge),
	}}
	after := attention.Snapshot{Sessions: map[string]attention.Status{
		"working":      st(attention.StateReadyForReview, attention.PendingMerge),
		"stillWaits":   st(attention.StateWaitingOnYou, attention.RunFailed),
		"toResolved":   st(attention.StateResolved),
		"reviewToWait": st(attention.StateWaitingOnYou, attention.DecisionOpen),
		"brandNew":     st(attention.StateWaitingOnYou, attention.DecisionOpen),
	}}
	got := Transitions(before, after)
	var ids []string
	for _, e := range got {
		ids = append(ids, e.SessionID)
	}
	if want := []string{"brandNew", "reviewToWait", "working"}; !slices.Equal(ids, want) {
		t.Fatalf("sessions = %v, want %v", ids, want)
	}
	if got[2].State != attention.StateReadyForReview || got[1].Reasons[0] != attention.DecisionOpen {
		t.Fatalf("events = %+v", got)
	}
}

func TestEventText(t *testing.T) {
	e := Event{Title: "Fix login", State: attention.StateWaitingOnYou, Reasons: []attention.Reason{attention.DecisionOpen}}
	if got := e.Text(); got != "Fix login is waiting on you: a question needs your answer" {
		t.Fatalf("text = %q", got)
	}
	e = Event{SessionID: "ses_1", State: attention.StateReadyForReview}
	if got := e.Text(); got != "ses_1 is ready for review" {
		t.Fatalf("text = %q", got)
	}
}

func TestOSNotifierPassesTextAsArguments(t *testing.T) {
	var gotName string
	var gotArgs []string
	run := func(_ context.Context, name string, args []string, _ []byte) error {
		gotName, gotArgs = name, args
		return nil
	}
	e := Event{Title: `Say "hi" \ now`, State: attention.StateWaitingOnYou}

	if err := (OSNotifier{GOOS: "darwin", Run: run}).Notify(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if gotName != "osascript" || gotArgs[len(gotArgs)-2] != "Reeve" || gotArgs[len(gotArgs)-1] != e.Text() {
		t.Fatalf("darwin: %s %q", gotName, gotArgs)
	}
	if err := (OSNotifier{GOOS: "linux", Run: run}).Notify(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if gotName != "notify-send" || !slices.Equal(gotArgs, []string{"--app-name=Reeve", "--", "Reeve", e.Text()}) {
		t.Fatalf("linux: %s %q", gotName, gotArgs)
	}
	if err := (OSNotifier{GOOS: "plan9", Run: run}).Notify(context.Background(), e); err == nil {
		t.Fatal("unsupported OS accepted")
	}
}

func TestCommandNotifierSendsJSONOnStdin(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "got.json")
	script := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat > \""+out+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e := Event{SessionID: "ses_1", ProjectID: "p1", Title: "Fix", State: attention.StateReadyForReview, Reasons: []attention.Reason{attention.PendingMerge}}
	if err := (CommandNotifier{Path: script}).Notify(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var got Event
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("%s: %v", data, err)
	}
	if got.SessionID != "ses_1" || got.State != attention.StateReadyForReview || got.Message == "" {
		t.Fatalf("event = %+v", got)
	}
}

func TestWebhookNotifierPostsJSON(t *testing.T) {
	var got Event
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s", r.Method, r.Header.Get("Content-Type"))
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
	}))
	defer srv.Close()
	if err := (WebhookNotifier{URL: srv.URL, Client: srv.Client()}).Notify(context.Background(), Event{SessionID: "ses_9", State: attention.StateWaitingOnYou}); err != nil {
		t.Fatal(err)
	}
	if got.SessionID != "ses_9" {
		t.Fatalf("posted = %+v", got)
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer failing.Close()
	if err := (WebhookNotifier{URL: failing.URL, Client: failing.Client()}).Notify(context.Background(), Event{}); err == nil {
		t.Fatal("502 not reported")
	}
}

func TestFromConfig(t *testing.T) {
	if n := FromConfig(config.NotifyConfig{}, "linux", "/home/me"); n != nil {
		t.Fatalf("disabled config built %#v", n)
	}
	n := FromConfig(config.NotifyConfig{OS: true, Command: "~/bin/hook", Webhook: "https://example.com/h"}, "darwin", "/home/me")
	multi, ok := n.(Multi)
	if !ok || len(multi) != 3 {
		t.Fatalf("notifier = %#v", n)
	}
	if c, ok := multi[1].(CommandNotifier); !ok || c.Path != "/home/me/bin/hook" {
		t.Fatalf("command = %#v", multi[1])
	}
}
