package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/store"
)

// Listing is the `reeve ls --json` output. Every list is present, empty or not.
type Listing struct {
	Sessions        []*ListedSession      `json:"sessions"`
	ActiveRuns      []*store.Run          `json:"active_runs"`
	LockedWorktrees []*store.Workspace    `json:"locked_worktrees"`
	PendingMerges   []*store.PendingMerge `json:"pending_merges"`
	OpenDecisions   []*store.Decision     `json:"open_decisions"`
}

// ListedSession is a session with its overview state, flattened into one
// JSON object.
type ListedSession struct {
	*store.Session
	State attention.State `json:"state"`
	// Checklist is the orchestrator's latest progress checklist, if any.
	Checklist *store.Checklist `json:"checklist,omitempty"`
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// --- ls ---

func (a *App) ls(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	all := fs.Bool("all", false, "list every project, not only the one containing the current directory")
	asJSON := fs.Bool("json", false, "print JSON")
	if positional, err := parseFlags(fs, args); err != nil {
		return err
	} else if len(positional) != 0 {
		return usageError("usage: reeve ls [--all] [--json]")
	}
	projects, err := a.Daemon.ListProjects(ctx)
	if err != nil {
		return err
	}
	if !*all {
		proj := projectForDir(projects, a.Cwd)
		if proj == nil {
			return fmt.Errorf("no Reeve project contains %s; use --all to list every project", a.Cwd)
		}
		projects = []*store.Project{proj}
	}

	listing := Listing{
		Sessions:        []*ListedSession{},
		ActiveRuns:      []*store.Run{},
		LockedWorktrees: []*store.Workspace{},
		PendingMerges:   []*store.PendingMerge{},
		OpenDecisions:   []*store.Decision{},
	}
	snap, err := a.Daemon.Attention(ctx)
	if err != nil {
		return err
	}
	inScope := map[string]bool{}
	for _, proj := range projects {
		sessions, err := a.Daemon.ListSessions(ctx, proj.ID)
		if err != nil {
			return err
		}
		for _, s := range sessions {
			inScope[s.ID] = true
			checklist, err := a.Daemon.Checklist(ctx, s.ID)
			if err != nil {
				return err
			}
			listing.Sessions = append(listing.Sessions, &ListedSession{Session: s, State: sessionState(snap, s), Checklist: checklist})
		}
		workspaces, err := a.Daemon.ListWorkspaces(ctx, proj.ID)
		if err != nil {
			return err
		}
		for _, ws := range workspaces {
			if ws.LockRunID != "" {
				listing.LockedWorktrees = append(listing.LockedWorktrees, ws)
			}
		}
		merges, err := a.Daemon.ListMerges(ctx, proj.ID, "pending")
		if err != nil {
			return err
		}
		listing.PendingMerges = append(listing.PendingMerges, merges...)
		decisions, err := a.Daemon.ListDecisions(ctx, proj.ID, store.DecisionOpen)
		if err != nil {
			return err
		}
		listing.OpenDecisions = append(listing.OpenDecisions, decisions...)
	}
	runs, err := a.Daemon.ListActiveRuns(ctx)
	if err != nil {
		return err
	}
	for _, r := range runs {
		if inScope[r.SessionID] {
			listing.ActiveRuns = append(listing.ActiveRuns, r)
		}
	}

	if *asJSON {
		return writeJSON(a.Out, listing)
	}
	return writeListing(a.Out, listing)
}

// sessionState reads a session's state from the snapshot. A session created
// after the snapshot was taken is idle, or resolved if already marked so.
func sessionState(snap attention.Snapshot, s *store.Session) attention.State {
	if st := snap.Sessions[s.ID].State; st != "" {
		return st
	}
	if s.Resolved {
		return attention.StateResolved
	}
	return attention.StateIdle
}

// progressLabel is " [done/total current step]", or "" without a checklist.
func progressLabel(c *store.Checklist) string {
	if c == nil {
		return ""
	}
	done, total := c.Progress()
	label := fmt.Sprintf("%d/%d", done, total)
	if cur := c.Current(); cur != "" {
		label += " " + cur
	}
	return " [" + label + "]"
}

// projectForDir returns the project whose root contains dir, preferring the
// deepest root.
func projectForDir(projects []*store.Project, dir string) *store.Project {
	dir = filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	var best *store.Project
	bestLen := -1
	for _, p := range projects {
		root := filepath.Clean(p.RootPath)
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if len(root) > bestLen {
			best, bestLen = p, len(root)
		}
	}
	return best
}

func writeListing(w io.Writer, l Listing) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSIONS")
	if len(l.Sessions) == 0 {
		fmt.Fprintln(tw, "  (none)")
	}
	for _, s := range l.Sessions {
		orch := s.OrchestratorAgent
		if s.OrchestratorModel != "" {
			orch += "/" + s.OrchestratorModel
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s%s\n", s.ID, s.State, orch, s.Title, progressLabel(s.Checklist))
	}
	fmt.Fprintln(tw, "\nACTIVE RUNS")
	if len(l.ActiveRuns) == 0 {
		fmt.Fprintln(tw, "  (none)")
	}
	for _, r := range l.ActiveRuns {
		agent := r.AgentID
		if r.Model != "" {
			agent += "/" + r.Model
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\tsession %s\n", r.ID, r.Status, r.Role, agent, r.SessionID)
	}
	fmt.Fprintln(tw, "\nLOCKED WORKTREES")
	if len(l.LockedWorktrees) == 0 {
		fmt.Fprintln(tw, "  (none)")
	}
	for _, ws := range l.LockedWorktrees {
		fmt.Fprintf(tw, "  %s\t%s\tlocked by %s\n", ws.Name, ws.Branch, ws.LockRunID)
	}
	fmt.Fprintln(tw, "\nPENDING MERGES")
	if len(l.PendingMerges) == 0 {
		fmt.Fprintln(tw, "  (none)")
	}
	for _, m := range l.PendingMerges {
		fmt.Fprintf(tw, "  %s\t%s\tworkspace %s\n", m.ID, m.Strategy, m.WorkspaceID)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w, "\nOPEN DECISIONS")
	if len(l.OpenDecisions) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, d := range l.OpenDecisions {
		fmt.Fprintf(w, "  %s  session %s\n    %s\n", d.ID, d.SessionID, d.Question)
		for i, o := range d.Options {
			rec := ""
			if i == d.Recommended {
				rec = " (recommended)"
			}
			fmt.Fprintf(w, "    %d. %s%s\n", i+1, o.Label, rec)
		}
	}
	fmt.Fprintln(w, "  Answer with: reeve decide <decision_id> <option number>")
	return nil
}

// --- session ---

const sessionUsage = "usage: reeve session resolve|reopen|unsnooze <session_id> [--json] | snooze <session_id> <duration such as 2h, or RFC 3339 time> [--json]"

func (a *App) session(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usageError(sessionUsage)
	}
	if args[0] == "snooze" || args[0] == "unsnooze" {
		return a.snooze(ctx, args[0] == "snooze", args[1:])
	}
	var resolved bool
	switch args[0] {
	case "resolve":
		resolved = true
	case "reopen":
	default:
		return usageError(sessionUsage)
	}
	fs := flag.NewFlagSet("session "+args[0], flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the session as JSON")
	positional, err := parseFlags(fs, args[1:])
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return usageError(sessionUsage)
	}
	sess, err := a.Daemon.ResolveSession(ctx, positional[0], resolved)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.Out, sess)
	}
	verb := "reopened"
	if sess.Resolved {
		verb = "resolved"
	}
	_, err = fmt.Fprintf(a.Out, "%s %s\n", verb, sess.ID)
	return err
}

// --- fork ---

const forkUsage = "usage: reeve fork <session_id> [--from <checkpoint_id>] [--title <title>] [--json]"

// fork starts a side quest from a session, or, with --from, a fork in a new
// worktree holding a checkpoint's files.
func (a *App) fork(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("fork", flag.ContinueOnError)
	from := fs.String("from", "", "checkpoint to fork from, in a new worktree")
	title := fs.String("title", "", "title for the new session")
	asJSON := fs.Bool("json", false, "print the session and worktree as JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return usageError(forkUsage)
	}
	sess, ws, err := a.Daemon.ForkSession(ctx, positional[0], *title, *from)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.Out, struct {
			Session   *store.Session   `json:"session"`
			Workspace *store.Workspace `json:"workspace,omitempty"`
		}{sess, ws})
	}
	if ws == nil {
		_, err = fmt.Fprintf(a.Out, "started side quest %s %q\n", sess.ID, sess.Title)
		return err
	}
	_, err = fmt.Fprintf(a.Out, "forked %s %q in %s (%s)\n", sess.ID, sess.Title, ws.Name, ws.Path)
	return err
}

// --- decide ---

const decideUsage = "usage: reeve decide <decision_id> <option number, from 1> [--json]"

func (a *App) decide(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("decide", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the decision as JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 2 {
		return usageError(decideUsage)
	}
	n, err := strconv.Atoi(positional[1])
	if err != nil || n < 1 {
		return usageError(decideUsage)
	}
	d, err := a.Daemon.AnswerDecision(ctx, positional[0], n-1)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.Out, d)
	}
	_, err = fmt.Fprintf(a.Out, "answered %s: %s\n", d.ID, d.Options[*d.Chosen].Label)
	return err
}

// --- events ---

func (a *App) events(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	session := fs.String("session", "", "only events for this session")
	run := fs.String("run", "", "only events for this run")
	asJSON := fs.Bool("json", false, "print one JSON envelope per line")
	if positional, err := parseFlags(fs, args); err != nil {
		return err
	} else if len(positional) != 0 {
		return usageError("usage: reeve events [--session <id>] [--run <id>] [--json]")
	}
	ch, err := a.Daemon.StreamEvents(ctx, *session)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(a.Out)
	for {
		select {
		case <-ctx.Done():
			return nil
		case env, open := <-ch:
			if !open {
				if ctx.Err() != nil {
					return nil
				}
				return errors.New("event stream closed by the daemon")
			}
			if *run != "" && env.RunID != *run {
				continue
			}
			if *asJSON {
				if err := enc.Encode(env); err != nil {
					return err
				}
				continue
			}
			if _, err := fmt.Fprintln(a.Out, formatEvent(env)); err != nil {
				return err
			}
		}
	}
}

func formatEvent(env events.Envelope) string {
	line := env.Timestamp.Local().Format("15:04:05") + " " + env.Type
	if env.RunID != "" {
		line += " " + env.RunID
	}
	if summary := summarisePayload(env.Payload); summary != "" {
		line += "  " + summary
	}
	return line
}

func summarisePayload(payload any) string {
	m, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := m[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	text := pick("status", "tool_name", "text", "error", "model")
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > 100 {
		text = string(r[:99]) + "…"
	}
	return text
}

// --- prompt ---

func (a *App) prompt(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("prompt", flag.ContinueOnError)
	session := fs.String("session", "", "session to prompt (required)")
	wait := fs.Bool("wait", false, "wait for the run to finish and print its output")
	timeout := fs.Duration("timeout", 0, "with --wait, give up after this long (exit 124)")
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	message := strings.TrimSpace(strings.Join(positional, " "))
	if *session == "" || message == "" || *timeout < 0 {
		return usageError(`usage: reeve prompt --session <id> [--wait] [--timeout 5m] [--json] "<message>"`)
	}
	return a.sendPrompt(ctx, *session, message, *wait, *timeout, *asJSON)
}

// sendPrompt starts a turn and prints its run ID, or with wait its outcome.
func (a *App) sendPrompt(ctx context.Context, sessionID, message string, wait bool, timeout time.Duration, asJSON bool) error {
	run, err := a.Daemon.StartPrompt(ctx, sessionID, message)
	if err != nil {
		return err
	}
	if !wait {
		if asJSON {
			return writeJSON(a.Out, run)
		}
		_, err := fmt.Fprintln(a.Out, run.ID)
		return err
	}
	return a.finish(ctx, run.ID, timeout, asJSON)
}

// finish waits for a run, prints it and returns its exit outcome.
func (a *App) finish(ctx context.Context, runID string, timeout time.Duration, asJSON bool) error {
	run, err := a.waitForRun(ctx, runID, timeout)
	if err != nil {
		return err
	}
	if err := a.printRun(run, asJSON); err != nil {
		return err
	}
	return runOutcome(run)
}

func (a *App) printRun(run *store.Run, asJSON bool) error {
	if asJSON {
		return writeJSON(a.Out, run)
	}
	if run.FinalOutput == "" {
		return nil
	}
	_, err := fmt.Fprintln(a.Out, run.FinalOutput)
	return err
}

// --- run read / wait ---

func (a *App) runRead(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run read", flag.ContinueOnError)
	withEvents := fs.Bool("events", false, "print the run's structured events instead of its output")
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return usageError("usage: reeve run read <run_id> [--events] [--json]")
	}
	runID := positional[0]
	if *withEvents {
		evs, err := a.Daemon.ListRunEvents(ctx, runID)
		if err != nil {
			return fmt.Errorf("run %s: %w", runID, err)
		}
		if evs == nil {
			evs = []*store.RunEvent{}
		}
		if *asJSON {
			return writeJSON(a.Out, evs)
		}
		for _, ev := range evs {
			var payload any
			_ = json.Unmarshal([]byte(ev.PayloadJSON), &payload)
			line := fmt.Sprintf("%4d %s", ev.Seq, ev.Kind)
			if s := summarisePayload(payload); s != "" {
				line += "  " + s
			}
			if _, err := fmt.Fprintln(a.Out, line); err != nil {
				return err
			}
		}
		return nil
	}
	run, err := a.Daemon.GetRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("run %s: %w", runID, err)
	}
	return a.printRun(run, *asJSON)
}

func (a *App) wait(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	timeout := fs.Duration("timeout", 0, "give up after this long (exit 124); zero waits indefinitely")
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 || *timeout < 0 {
		return usageError("usage: reeve wait <run_id> [--timeout 5m] [--json]")
	}
	return a.finish(ctx, positional[0], *timeout, *asJSON)
}
