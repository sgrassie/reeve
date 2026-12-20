package coordinator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/github"
	"github.com/stuart/reeve/internal/store"
)

type fakeGitHub struct {
	mu     sync.Mutex
	status map[github.PRRef]*github.PRStatus
	err    error
}

func (f *fakeGitHub) set(ref github.PRRef, st *github.PRStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status == nil {
		f.status = map[github.PRRef]*github.PRStatus{}
	}
	f.status[ref] = st
}

func (f *fakeGitHub) PRStatus(_ context.Context, ref github.PRRef) (*github.PRStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return f.status[ref], nil
}

func (f *fakeGitHub) Login(context.Context) (string, error) { return "me", nil }

var prRef = github.PRRef{Owner: "acme", Repo: "app", Number: 12}

func TestTurnOutputLinkingAPRStartsAWatchOnlyWhenTheProjectOptsIn(t *testing.T) {
	ctx := context.Background()
	c, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	captureOrchestrator(t, c) // replies "Done: <prompt>"

	if _, err := c.SendPrompt(ctx, sess.ID, "opened https://github.com/acme/app/pull/12"); err != nil {
		t.Fatal(err)
	}
	if ws, _ := c.ListPRWatches(ctx, store.PRWatchFilter{SessionID: sess.ID}); len(ws) != 0 {
		t.Fatalf("watched without opt-in: %+v", ws)
	}
	if _, err := c.WatchPR(ctx, sess.ID, "acme/app#12"); !errors.Is(err, ErrPRWatchingOff) {
		t.Fatalf("manual watch without opt-in: err = %v", err)
	}

	if err := c.SetProjectWatchPRs(ctx, proj.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SendPrompt(ctx, sess.ID, "opened https://github.com/acme/app/pull/12"); err != nil {
		t.Fatal(err)
	}
	ws, _ := c.ListPRWatches(ctx, store.PRWatchFilter{SessionID: sess.ID})
	if len(ws) != 1 || ws[0].Number != 12 || !ws[0].Active {
		t.Fatalf("watches = %+v", ws)
	}
}

func TestPollWakesTheSessionOnFailuresAndFlagsGreenPRs(t *testing.T) {
	ctx := context.Background()
	c, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	requests := captureOrchestrator(t, c)
	gh := &fakeGitHub{}
	c.SetGitHub(gh)
	_ = c.SetProjectWatchPRs(ctx, proj.ID, true)
	if _, err := c.WatchPR(ctx, sess.ID, "https://github.com/acme/app/pull/12"); err != nil {
		t.Fatal(err)
	}

	// First poll: baseline, checks still running, no wake.
	gh.set(prRef, &github.PRStatus{State: "open", HeadSHA: "a1", Checks: []github.Check{{Name: "test", Status: "in_progress"}}})
	c.PollPRs(ctx)
	if n := len(requests()); n != 0 {
		t.Fatalf("woke %d times on the first poll", n)
	}

	gh.set(prRef, &github.PRStatus{State: "open", HeadSHA: "a1", Checks: []github.Check{{Name: "test", Status: "completed", Conclusion: "failure"}}})
	c.PollPRs(ctx)
	waitFor(t, func() bool { return len(requests()) == 1 })
	if p := requests()[0].Prompt; !strings.Contains(p, "acme/app#12") || !strings.Contains(p, "Checks failed") || !strings.Contains(p, "test") {
		t.Fatalf("wake prompt = %q", p)
	}
	waitFor(t, func() bool { s, _ := c.store.GetSession(ctx, sess.ID); return s.Status == store.SessionIdle })
	c.PollPRs(ctx)
	if n := len(requests()); n != 1 {
		t.Fatalf("failure woke the session %d times", n)
	}

	gh.set(prRef, &github.PRStatus{State: "open", HeadSHA: "b2", Checks: []github.Check{{Name: "test", Status: "completed", Conclusion: "success"}}})
	c.PollPRs(ctx)
	snap, _ := c.Attention(ctx)
	if st := snap.Sessions[sess.ID]; st.State != attention.StateReadyForReview {
		t.Fatalf("green PR: session state = %+v", st)
	}

	gh.set(prRef, &github.PRStatus{State: "merged", HeadSHA: "b2"})
	c.PollPRs(ctx)
	ws, _ := c.ListPRWatches(ctx, store.PRWatchFilter{SessionID: sess.ID})
	if ws[0].Active || ws[0].Ready {
		t.Fatalf("merged watch = %+v", ws[0])
	}
}

func TestPollRetriesWhileTheSessionIsBusyAndRecordsErrors(t *testing.T) {
	ctx := context.Background()
	c, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	requests := captureOrchestrator(t, c)
	gh := &fakeGitHub{}
	c.SetGitHub(gh)
	_ = c.SetProjectWatchPRs(ctx, proj.ID, true)
	w, _ := c.WatchPR(ctx, sess.ID, "acme/app#12")
	gh.set(prRef, &github.PRStatus{State: "open", HeadSHA: "a1"})
	c.PollPRs(ctx)

	release, err := c.acquireSession(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	gh.set(prRef, &github.PRStatus{State: "open", HeadSHA: "a1", Comments: []github.Comment{{ID: 5, Author: "alice", Body: "please rename"}}})
	c.PollPRs(ctx)
	release()
	if n := len(requests()); n != 0 {
		t.Fatalf("woke a busy session: %d", n)
	}
	c.PollPRs(ctx)
	waitFor(t, func() bool { return len(requests()) == 1 })
	if p := requests()[0].Prompt; !strings.Contains(p, "please rename") {
		t.Fatalf("retried prompt = %q", p)
	}

	gh.mu.Lock()
	gh.err = errors.New("gh: not signed in")
	gh.mu.Unlock()
	c.PollPRs(ctx)
	got, _ := c.store.GetPRWatch(ctx, w.ID)
	if !strings.Contains(got.LastError, "not signed in") || !got.Active {
		t.Fatalf("watch after error = %+v", got)
	}

	// Turning the project off stops polling it.
	gh.mu.Lock()
	gh.err = nil
	gh.mu.Unlock()
	_ = c.SetProjectWatchPRs(ctx, proj.ID, false)
	waitFor(t, func() bool { s, _ := c.store.GetSession(ctx, sess.ID); return s.Status == store.SessionIdle })
	gh.set(prRef, &github.PRStatus{State: "open", HeadSHA: "a1", Comments: []github.Comment{{ID: 5, Author: "alice"}, {ID: 6, Author: "alice", Body: "again"}}})
	c.PollPRs(ctx)
	if n := len(requests()); n != 1 {
		t.Fatalf("polled a project that opted out: %d wakes", n)
	}
}
