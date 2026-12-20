// Package github watches pull requests through the gh CLI on the daemon host.
// Diff is pure, so what wakes a session can be tested without GitHub.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// PRRef names a pull request.
type PRRef struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

func (r PRRef) String() string { return fmt.Sprintf("%s/%s#%d", r.Owner, r.Repo, r.Number) }

// URL is the pull request's page.
func (r PRRef) URL() string {
	return fmt.Sprintf("https://github.com/%s/%s/pull/%d", r.Owner, r.Repo, r.Number)
}

const namePart = `[A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9_])?`

var (
	prURL   = regexp.MustCompile(`https://github\.com/(` + namePart + `)/(` + namePart + `)/pull/(\d+)`)
	prShort = regexp.MustCompile(`^(` + namePart + `)/(` + namePart + `)#(\d+)$`)
)

// FindPRs returns the distinct pull requests linked in text, in order.
func FindPRs(text string) []PRRef {
	var out []PRRef
	for _, m := range prURL.FindAllStringSubmatch(text, -1) {
		n, err := strconv.Atoi(m[3])
		if err != nil || n <= 0 {
			continue
		}
		ref := PRRef{m[1], m[2], n}
		if !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// ParsePR reads a pull request URL or owner/repo#number.
func ParsePR(s string) (PRRef, error) {
	s = strings.TrimSpace(s)
	if m := prShort.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[3])
		if n > 0 {
			return PRRef{m[1], m[2], n}, nil
		}
	}
	if strings.HasPrefix(s, "https://github.com/") {
		if refs := FindPRs(s); len(refs) == 1 {
			return refs[0], nil
		}
	}
	return PRRef{}, fmt.Errorf("%q is not a GitHub pull request URL or owner/repo#number", s)
}

// Check is one check run on the head commit.
type Check struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"html_url"`
}

// Review is a submitted review.
type Review struct {
	ID          int64     `json:"id"`
	Author      string    `json:"author"`
	State       string    `json:"state"`
	Body        string    `json:"body"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// Comment is a comment on the conversation or on a line of the diff (Path set).
type Comment struct {
	ID        int64     `json:"id"`
	Author    string    `json:"author"`
	Path      string    `json:"path,omitempty"`
	Line      int       `json:"line,omitempty"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

// PRStatus is a pull request as one poll sees it.
type PRStatus struct {
	// State is open, closed or merged.
	State    string
	HeadSHA  string
	Checks   []Check
	Reviews  []Review
	Comments []Comment
}

// Event kinds.
const (
	EventChecksFailed = "checks_failed"
	EventReview       = "review"
	EventComment      = "comment"
	EventMerged       = "merged"
	EventClosed       = "closed"
)

// Event is something on the pull request the session should hear about.
type Event struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// Wakes reports whether the event should start a turn in the session.
func (e Event) Wakes() bool {
	return e.Kind == EventChecksFailed || e.Kind == EventReview || e.Kind == EventComment
}

// WatchState is what the watcher remembers between polls.
type WatchState struct {
	// Started is set after the first poll, which takes existing feedback as
	// already seen.
	Started bool   `json:"started"`
	HeadSHA string `json:"head_sha"`
	// Verdict is the checks outcome announced for HeadSHA: pending, failed,
	// passed, or "" when there are no checks.
	Verdict string   `json:"verdict"`
	Seen    []string `json:"seen"`
	// Ready is set while every check on the head passed.
	Ready bool `json:"ready"`
	// Done is set once the pull request is merged or closed.
	Done bool `json:"done"`
}

var failing = []string{"failure", "timed_out", "cancelled", "action_required", "startup_failure"}

// verdict sums up the checks: "", pending, failed or passed.
func verdict(checks []Check) (string, []Check) {
	if len(checks) == 0 {
		return "", nil
	}
	var failed []Check
	pending := false
	for _, c := range checks {
		if c.Status != "completed" {
			pending = true
			continue
		}
		if slices.Contains(failing, c.Conclusion) {
			failed = append(failed, c)
		}
	}
	switch {
	case len(failed) > 0 && !pending:
		return "failed", failed
	case pending:
		return "pending", nil
	default:
		return "passed", nil
	}
}

// Diff compares a poll with the remembered state. self is the account the
// daemon's gh uses; agentWindow reports whether a time falls inside one of
// the session's runs, so the agent's own replies (posted as self) are not fed
// back to it while the user's comments from the same account still are.
func Diff(prev WatchState, cur *PRStatus, self string, agentWindow func(time.Time) bool) ([]Event, WatchState) {
	next := prev
	next.Seen = slices.Clone(prev.Seen)
	var evs []Event
	switch cur.State {
	case "merged":
		next.Done, next.Ready = true, false
		return []Event{{Kind: EventMerged, Text: "The pull request was merged."}}, next
	case "closed":
		next.Done, next.Ready = true, false
		return []Event{{Kind: EventClosed, Text: "The pull request was closed without merging."}}, next
	}

	if cur.HeadSHA != prev.HeadSHA {
		next.HeadSHA, next.Verdict = cur.HeadSHA, ""
	}
	v, failed := verdict(cur.Checks)
	if v != next.Verdict {
		if v == "failed" {
			var b strings.Builder
			fmt.Fprintf(&b, "Checks failed on %s:", short(cur.HeadSHA))
			for _, c := range failed {
				fmt.Fprintf(&b, "\n- %s (%s)", c.Name, c.Conclusion)
				if c.URL != "" {
					fmt.Fprintf(&b, " %s", c.URL)
				}
			}
			evs = append(evs, Event{Kind: EventChecksFailed, Text: b.String()})
		}
		next.Verdict = v
	}
	next.Ready = v == "passed"

	fresh := func(key string) bool {
		if slices.Contains(next.Seen, key) {
			return false
		}
		next.Seen = append(next.Seen, key)
		return prev.Started
	}
	ownReply := func(author string, at time.Time) bool { return author == self && agentWindow(at) }
	for _, r := range cur.Reviews {
		if !fresh(fmt.Sprintf("review:%d", r.ID)) || ownReply(r.Author, r.SubmittedAt) {
			continue
		}
		if strings.TrimSpace(r.Body) == "" && r.State != "CHANGES_REQUESTED" {
			continue
		}
		evs = append(evs, Event{Kind: EventReview, Text: fmt.Sprintf("%s left a review (%s): %s", r.Author, strings.ToLower(strings.ReplaceAll(r.State, "_", " ")), strings.TrimSpace(r.Body))})
	}
	for _, c := range cur.Comments {
		if !fresh(fmt.Sprintf("comment:%d", c.ID)) || ownReply(c.Author, c.CreatedAt) {
			continue
		}
		where := ""
		if c.Path != "" {
			where = " on " + c.Path
			if c.Line > 0 {
				where += ":" + strconv.Itoa(c.Line)
			}
		}
		evs = append(evs, Event{Kind: EventComment, Text: fmt.Sprintf("%s commented%s: %s", c.Author, where, strings.TrimSpace(c.Body))})
	}
	next.Started = true
	return evs, next
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// Client reads pull requests.
type Client interface {
	PRStatus(ctx context.Context, ref PRRef) (*PRStatus, error)
	Login(ctx context.Context) (string, error)
}

// GHClient reads GitHub through the gh CLI, using its sign-in on the daemon
// host. Arguments go to gh directly, never through a shell.
type GHClient struct {
	Path string
	// Run executes a command and returns its standard output; nil means
	// os/exec.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func (g *GHClient) api(ctx context.Context, path string, out any) error {
	run := g.Run
	if run == nil {
		run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).Output()
		}
	}
	name := g.Path
	if name == "" {
		name = "gh"
	}
	b, err := run(ctx, name, "api", path)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return fmt.Errorf("gh api %s: %s", path, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return fmt.Errorf("gh api %s: %w", path, err)
	}
	return json.Unmarshal(b, out)
}

type ghUser struct {
	Login string `json:"login"`
}

// Login is the account gh is signed in as.
func (g *GHClient) Login(ctx context.Context) (string, error) {
	var u ghUser
	err := g.api(ctx, "user", &u)
	return u.Login, err
}

// PRStatus reads a pull request, its head's check runs, reviews and comments
// (the first 100 of each).
func (g *GHClient) PRStatus(ctx context.Context, ref PRRef) (*PRStatus, error) {
	base := fmt.Sprintf("repos/%s/%s", ref.Owner, ref.Repo)
	var pr struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := g.api(ctx, fmt.Sprintf("%s/pulls/%d", base, ref.Number), &pr); err != nil {
		return nil, err
	}
	st := &PRStatus{State: pr.State, HeadSHA: pr.Head.SHA}
	if pr.Merged {
		st.State = "merged"
	}
	if st.State != "open" {
		return st, nil
	}
	var checks struct {
		CheckRuns []Check `json:"check_runs"`
	}
	if err := g.api(ctx, fmt.Sprintf("%s/commits/%s/check-runs?per_page=100", base, pr.Head.SHA), &checks); err != nil {
		return nil, err
	}
	st.Checks = checks.CheckRuns
	var reviews []struct {
		ID          int64     `json:"id"`
		User        ghUser    `json:"user"`
		State       string    `json:"state"`
		Body        string    `json:"body"`
		SubmittedAt time.Time `json:"submitted_at"`
	}
	if err := g.api(ctx, fmt.Sprintf("%s/pulls/%d/reviews?per_page=100", base, ref.Number), &reviews); err != nil {
		return nil, err
	}
	for _, r := range reviews {
		st.Reviews = append(st.Reviews, Review{ID: r.ID, Author: r.User.Login, State: r.State, Body: r.Body, SubmittedAt: r.SubmittedAt})
	}
	type ghComment struct {
		ID        int64     `json:"id"`
		User      ghUser    `json:"user"`
		Path      string    `json:"path"`
		Line      int       `json:"line"`
		Body      string    `json:"body"`
		CreatedAt time.Time `json:"created_at"`
	}
	for _, path := range []string{fmt.Sprintf("%s/pulls/%d/comments?per_page=100", base, ref.Number), fmt.Sprintf("%s/issues/%d/comments?per_page=100", base, ref.Number)} {
		var comments []ghComment
		if err := g.api(ctx, path, &comments); err != nil {
			return nil, err
		}
		for _, c := range comments {
			st.Comments = append(st.Comments, Comment{ID: c.ID, Author: c.User.Login, Path: c.Path, Line: c.Line, Body: c.Body, CreatedAt: c.CreatedAt})
		}
	}
	return st, nil
}
