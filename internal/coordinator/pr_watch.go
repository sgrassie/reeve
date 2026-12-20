package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/stuart/reeve/internal/github"
	"github.com/stuart/reeve/internal/store"
)

// ErrPRWatchingOff is returned when a project has not opted in to watching
// pull requests.
var ErrPRWatchingOff = errors.New("pull request watching is off for this project")

// agentReplyGrace extends each run's window, so a comment the agent posted
// just before its run ended is still recognised as its own.
const agentReplyGrace = time.Minute

// SetGitHub sets the client the pull request watcher reads GitHub with.
func (c *Coordinator) SetGitHub(gh github.Client) {
	c.mu.Lock()
	c.github = gh
	c.mu.Unlock()
}

func (c *Coordinator) githubClient() github.Client {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.github
}

// SetProjectWatchPRs turns pull request watching on or off for a project.
func (c *Coordinator) SetProjectWatchPRs(ctx context.Context, projectID string, on bool) error {
	if err := c.store.SetProjectWatchPRs(ctx, projectID, on); err != nil {
		return err
	}
	c.bus.Publish("pr.watching_changed", "", map[string]any{"project_id": projectID, "watch_prs": on})
	return nil
}

// ListPRWatches returns matching watches.
func (c *Coordinator) ListPRWatches(ctx context.Context, f store.PRWatchFilter) ([]*store.PRWatch, error) {
	return c.store.ListPRWatches(ctx, f)
}

// WatchPR starts watching a pull request (a URL or owner/repo#number) for a
// session. The session's project must have opted in.
func (c *Coordinator) WatchPR(ctx context.Context, sessionID, pr string) (*store.PRWatch, error) {
	ref, err := github.ParsePR(pr)
	if err != nil {
		return nil, err
	}
	sess, err := c.store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	proj, err := c.store.GetProject(ctx, sess.ProjectID)
	if err != nil {
		return nil, err
	}
	if !proj.WatchPRs {
		return nil, ErrPRWatchingOff
	}
	return c.addWatch(ctx, sess.ID, ref)
}

func (c *Coordinator) addWatch(ctx context.Context, sessionID string, ref github.PRRef) (*store.PRWatch, error) {
	w, created, err := c.store.AddPRWatch(ctx, &store.PRWatch{SessionID: sessionID, Owner: ref.Owner, Repo: ref.Repo, Number: ref.Number})
	if err != nil {
		return nil, err
	}
	if created {
		c.bus.Publish("pr.watched", sessionID, w)
	}
	return w, nil
}

// UnwatchPR stops watching a pull request.
func (c *Coordinator) UnwatchPR(ctx context.Context, id string) (*store.PRWatch, error) {
	w, err := c.store.GetPRWatch(ctx, id)
	if err != nil {
		return nil, err
	}
	w.Active, w.Ready = false, false
	if err := c.store.UpdatePRWatch(ctx, w); err != nil {
		return nil, err
	}
	c.bus.Publish("pr.updated", w.SessionID, w)
	return w, nil
}

// autoWatchPRs starts watching the pull requests an orchestrator turn linked
// to, when the session's project has opted in.
func (c *Coordinator) autoWatchPRs(ctx context.Context, sess *store.Session, output string) {
	refs := github.FindPRs(output)
	if len(refs) == 0 || sess.Kind == store.SessionKindProject {
		return
	}
	proj, err := c.store.GetProject(ctx, sess.ProjectID)
	if err != nil || !proj.WatchPRs {
		return
	}
	for _, ref := range refs {
		if _, err := c.addWatch(ctx, sess.ID, ref); err != nil {
			slog.Warn("watch pull request", "session", sess.ID, "pr", ref.String(), "err", err)
		}
	}
}

// StartPRWatcher polls watched pull requests every interval until ctx ends.
// It does nothing without a GitHub client.
func (c *Coordinator) StartPRWatcher(ctx context.Context, interval time.Duration) {
	if c.githubClient() == nil {
		return
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.PollPRs(ctx)
			}
		}
	}()
}

// PollPRs checks every active watch in projects that opted in once.
func (c *Coordinator) PollPRs(ctx context.Context) {
	gh := c.githubClient()
	if gh == nil {
		return
	}
	watches, err := c.store.ListPRWatches(ctx, store.PRWatchFilter{ActiveOnly: true})
	if err != nil || len(watches) == 0 {
		return
	}
	optedIn := map[string]bool{}
	self := ""
	selfKnown := false
	for _, w := range watches {
		on, seen := optedIn[w.ProjectID]
		if !seen {
			if p, err := c.store.GetProject(ctx, w.ProjectID); err == nil {
				on = p.WatchPRs && !p.Paused
			}
			optedIn[w.ProjectID] = on
		}
		if !on {
			continue
		}
		if !selfKnown {
			self, _ = gh.Login(ctx)
			selfKnown = true
		}
		c.pollWatch(ctx, gh, w, self)
	}
}

func (c *Coordinator) pollWatch(ctx context.Context, gh github.Client, w *store.PRWatch, self string) {
	ref := github.PRRef{Owner: w.Owner, Repo: w.Repo, Number: w.Number}
	status, err := gh.PRStatus(ctx, ref)
	if err != nil {
		w.LastError = err.Error()
		if uerr := c.store.UpdatePRWatch(ctx, w); uerr != nil {
			slog.Warn("record pr watch error", "watch", w.ID, "err", uerr)
		}
		return
	}
	var prev github.WatchState
	_ = json.Unmarshal([]byte(w.StateJSON), &prev)
	events, next := github.Diff(prev, status, self, c.agentWindow(ctx, w.SessionID))

	var wake []github.Event
	for _, e := range events {
		if e.Wakes() {
			wake = append(wake, e)
		}
	}
	if len(wake) > 0 {
		if _, err := c.StartPrompt(ctx, w.SessionID, prPrompt(ref, wake)); err != nil {
			if !errors.Is(err, ErrSessionBusy) {
				slog.Warn("wake session for pull request", "session", w.SessionID, "pr", ref.String(), "err", err)
			}
			// Leave the state as it was, so the next poll tries again.
			return
		}
	}
	b, _ := json.Marshal(next)
	changed := w.Ready != next.Ready || next.Done || len(events) > 0 || w.LastError != ""
	w.StateJSON, w.Ready, w.LastError = string(b), next.Ready, ""
	if next.Done {
		w.Active = false
	}
	if err := c.store.UpdatePRWatch(ctx, w); err != nil {
		slog.Warn("save pr watch", "watch", w.ID, "err", err)
		return
	}
	if changed {
		c.bus.Publish("pr.updated", w.SessionID, w)
	}
}

// agentWindow reports whether a time falls inside one of the session's runs
// (plus a short grace), when its agents may have posted on GitHub as the
// user's gh account.
func (c *Coordinator) agentWindow(ctx context.Context, sessionID string) func(time.Time) bool {
	runs, err := c.store.ListRunsBySession(ctx, sessionID)
	if err != nil {
		return func(time.Time) bool { return false }
	}
	type span struct{ from, to time.Time }
	spans := make([]span, 0, len(runs))
	for _, r := range runs {
		end := time.Now()
		if r.EndedAt != nil {
			end = *r.EndedAt
		}
		spans = append(spans, span{r.StartedAt, end.Add(agentReplyGrace)})
	}
	return func(at time.Time) bool {
		for _, s := range spans {
			if !at.Before(s.from) && !at.After(s.to) {
				return true
			}
		}
		return false
	}
}

// prPrompt tells the session's orchestrator what happened on its PR.
func prPrompt(ref github.PRRef, events []github.Event) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Update on your pull request %s (%s):\n", ref, ref.URL())
	for _, e := range events {
		fmt.Fprintf(&b, "\n%s\n", clip(e.Text, 1500))
	}
	b.WriteString("\nAddress this: fix failing checks and act on review feedback in the PR's worktree, push the fixes, and reply where a reviewer asked something. If a failure is not caused by this PR, say so and why.")
	return b.String()
}
