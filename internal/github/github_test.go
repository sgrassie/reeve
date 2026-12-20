package github

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFindPRURLs(t *testing.T) {
	text := "Opened https://github.com/acme/app/pull/12 and see https://github.com/acme/app/pull/12#discussion_r1, " +
		"also (https://github.com/other-org/lib.go/pull/7). Not https://github.com/acme/app/issues/3."
	got := FindPRs(text)
	want := []PRRef{{"acme", "app", 12}, {"other-org", "lib.go", 7}}
	if !slices.Equal(got, want) {
		t.Fatalf("FindPRs = %v, want %v", got, want)
	}
	if ref, err := ParsePR("https://github.com/acme/app/pull/12/files"); err != nil || ref != (PRRef{"acme", "app", 12}) {
		t.Fatalf("ParsePR = %v, %v", ref, err)
	}
	if _, err := ParsePR("acme/app#12"); err != nil {
		t.Fatalf("short form: %v", err)
	}
	if _, err := ParsePR("https://example.com/acme/app/pull/12"); err == nil {
		t.Fatal("accepted a non-GitHub URL")
	}
	if got := (PRRef{"acme", "app", 12}).URL(); got != "https://github.com/acme/app/pull/12" {
		t.Fatalf("URL = %s", got)
	}
}

var (
	t0    = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	never = func(time.Time) bool { return false }
)

func open(sha string, checks ...Check) *PRStatus {
	return &PRStatus{State: "open", HeadSHA: sha, Checks: checks}
}

func kinds(evs []Event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Kind)
	}
	return out
}

func TestFirstPollBaselinesOldFeedback(t *testing.T) {
	st := open("a1", Check{Name: "test", Status: "completed", Conclusion: "success"})
	st.Comments = []Comment{{ID: 1, Author: "rev", Body: "old", CreatedAt: t0}}
	evs, next := Diff(WatchState{}, st, "me", never)
	if len(evs) != 0 || !next.Ready || !slices.Contains(next.Seen, "comment:1") || next.HeadSHA != "a1" {
		t.Fatalf("events %v, next %+v", kinds(evs), next)
	}
}

func TestChecksFailOncePerHeadAndPassMakesReady(t *testing.T) {
	prev := WatchState{Started: true, HeadSHA: "a1"}
	pending := open("a1", Check{Name: "test", Status: "in_progress"})
	evs, prev := Diff(prev, pending, "me", never)
	if len(evs) != 0 || prev.Ready {
		t.Fatalf("pending: %v %+v", kinds(evs), prev)
	}
	failed := open("a1", Check{Name: "test", Status: "completed", Conclusion: "failure", URL: "https://ci/1"}, Check{Name: "lint", Status: "completed", Conclusion: "success"})
	evs, prev = Diff(prev, failed, "me", never)
	if !slices.Equal(kinds(evs), []string{EventChecksFailed}) || !strings.Contains(evs[0].Text, "test") || strings.Contains(evs[0].Text, "lint") {
		t.Fatalf("failed: %v", evs)
	}
	if evs, _ = Diff(prev, failed, "me", never); len(evs) != 0 {
		t.Fatalf("failure repeated: %v", kinds(evs))
	}
	fixed := open("b2", Check{Name: "test", Status: "completed", Conclusion: "success"})
	evs, prev = Diff(prev, fixed, "me", never)
	if len(evs) != 0 || !prev.Ready || prev.HeadSHA != "b2" {
		t.Fatalf("fixed: %v %+v", kinds(evs), prev)
	}
	// A new push resets readiness until its checks finish.
	_, prev = Diff(prev, open("c3", Check{Name: "test", Status: "queued"}), "me", never)
	if prev.Ready {
		t.Fatal("still ready while the new head's checks run")
	}
	// No checks at all is not "passed".
	if _, next := Diff(prev, open("d4"), "me", never); next.Ready {
		t.Fatal("ready with no checks")
	}
}

func TestNewFeedbackWakesButNotTheAgentsOwnReplies(t *testing.T) {
	prev := WatchState{Started: true, HeadSHA: "a1"}
	agentWindow := func(at time.Time) bool { return at.Equal(t0.Add(time.Minute)) }
	st := open("a1")
	st.Reviews = []Review{{ID: 10, Author: "alice", State: "CHANGES_REQUESTED", Body: "Rename this", SubmittedAt: t0}}
	st.Comments = []Comment{
		{ID: 11, Author: "alice", Path: "main.go", Line: 4, Body: "typo", CreatedAt: t0},
		{ID: 12, Author: "me", Body: "Fixed in b2", CreatedAt: t0.Add(time.Minute)},          // the agent, during its turn
		{ID: 13, Author: "me", Body: "Please also add a test", CreatedAt: t0.Add(time.Hour)}, // the user, same account
	}
	evs, next := Diff(prev, st, "me", agentWindow)
	if !slices.Equal(kinds(evs), []string{EventReview, EventComment, EventComment}) {
		t.Fatalf("events = %v", evs)
	}
	joined := evs[0].Text + evs[1].Text + evs[2].Text
	if !strings.Contains(joined, "Rename this") || !strings.Contains(joined, "main.go:4") || !strings.Contains(joined, "add a test") || strings.Contains(joined, "Fixed in b2") {
		t.Fatalf("texts = %q", joined)
	}
	if evs, _ = Diff(next, st, "me", agentWindow); len(evs) != 0 {
		t.Fatalf("feedback repeated: %v", kinds(evs))
	}
	// An approval with no body is not worth a turn, but is still seen.
	st.Reviews = append(st.Reviews, Review{ID: 14, Author: "bob", State: "APPROVED", SubmittedAt: t0})
	if evs, _ = Diff(next, st, "me", agentWindow); len(evs) != 0 {
		t.Fatalf("empty approval woke the session: %v", evs)
	}
}

func TestMergedOrClosedStopsTheWatch(t *testing.T) {
	prev := WatchState{Started: true, HeadSHA: "a1", Ready: true}
	evs, next := Diff(prev, &PRStatus{State: "merged", HeadSHA: "a1"}, "me", never)
	if !slices.Equal(kinds(evs), []string{EventMerged}) || !next.Done || next.Ready {
		t.Fatalf("merged: %v %+v", kinds(evs), next)
	}
	evs, next = Diff(prev, &PRStatus{State: "closed", HeadSHA: "a1"}, "me", never)
	if !slices.Equal(kinds(evs), []string{EventClosed}) || !next.Done {
		t.Fatalf("closed: %v %+v", kinds(evs), next)
	}
}

func TestGHClientReadsAPullRequest(t *testing.T) {
	calls := map[string]string{
		"repos/acme/app/pulls/12":                           `{"state":"open","merged":false,"head":{"sha":"a1"}}`,
		"repos/acme/app/commits/a1/check-runs?per_page=100": `{"check_runs":[{"name":"test","status":"completed","conclusion":"failure","html_url":"https://ci/1"}]}`,
		"repos/acme/app/pulls/12/reviews?per_page=100":      `[{"id":10,"user":{"login":"alice"},"state":"COMMENTED","body":"hm","submitted_at":"2026-12-20T10:00:00Z"}]`,
		"repos/acme/app/pulls/12/comments?per_page=100":     `[{"id":11,"user":{"login":"alice"},"path":"a.go","line":3,"body":"x","created_at":"2026-12-20T10:00:00Z"}]`,
		"repos/acme/app/issues/12/comments?per_page=100":    `[{"id":12,"user":{"login":"bob"},"body":"y","created_at":"2026-12-20T10:00:00Z"}]`,
		"user": `{"login":"me"}`,
	}
	var argv0 string
	gh := &GHClient{Path: "/usr/bin/gh", Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		argv0 = name
		if len(args) != 2 || args[0] != "api" {
			return nil, errors.New("unexpected args")
		}
		out, ok := calls[args[1]]
		if !ok {
			return nil, errors.New("no fixture for " + args[1])
		}
		return []byte(out), nil
	}}
	st, err := gh.PRStatus(context.Background(), PRRef{"acme", "app", 12})
	if err != nil {
		t.Fatal(err)
	}
	if argv0 != "/usr/bin/gh" || st.State != "open" || st.HeadSHA != "a1" || len(st.Checks) != 1 || st.Checks[0].Conclusion != "failure" ||
		len(st.Reviews) != 1 || len(st.Comments) != 2 || st.Comments[0].Path != "a.go" || st.Comments[1].Author != "bob" {
		t.Fatalf("status = %+v", st)
	}
	if login, err := gh.Login(context.Background()); err != nil || login != "me" {
		t.Fatalf("login = %q, %v", login, err)
	}
}
