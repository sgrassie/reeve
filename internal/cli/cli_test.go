package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/api"
	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/client"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

type fixture struct {
	app     *App
	out     *bytes.Buffer
	client  *client.Client
	session *store.Session
	repo    string
	mock    *adapter.MockAdapter
	st      *store.Store
}

// newFixture serves the real daemon API over HTTP with a mock orchestrator,
// the way `reeve` talks to `reeved`.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	repo := t.TempDir()
	_ = os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644)
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", "."}, {"commit", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	cfg.Daemon.OutputsRoot = t.TempDir()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	mock := adapter.NewMock("claude", "claude-sub", nil)
	coord := coordinator.New(cfg, st, gitwt.NewManager(st, cfg.Daemon.WorktreeRoot), events.NewBus(st), qe, models.NewClient(cfg, qe),
		map[string]adapter.AgentAdapter{"claude": mock})
	srv := httptest.NewServer(api.NewServer(coord))
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = coord.Shutdown(shutdownCtx)
		srv.CloseClientConnections()
		srv.Close()
	})
	cl := client.New(srv.URL)
	_, sess, err := cl.CreateSession(ctx, repo, "CLI", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	out := &bytes.Buffer{}
	return &fixture{
		app:     &App{Daemon: cl, Out: out, Cwd: repo, PollInterval: 10 * time.Millisecond},
		out:     out,
		client:  cl,
		session: sess,
		repo:    repo,
		mock:    mock,
		st:      st,
	}
}

// block makes every orchestrator turn wait until the returned func is called.
func (f *fixture) block(t *testing.T, output string) func() {
	release := make(chan struct{})
	f.mock.SetHandler(func(ctx context.Context, _ adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		emit(adapter.StreamEvent{Kind: "text", Text: "working"})
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &adapter.RunResult{FinalOutput: output}, nil
	})
	var once sync.Once
	return func() { once.Do(func() { close(release) }) }
}

func exitCode(err error) int {
	var exit *ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	if err != nil {
		return 1
	}
	return 0
}

func TestPromptWithoutWaitPrintsTheRunID(t *testing.T) {
	f := newFixture(t)
	release := f.block(t, "done")
	defer release()

	err := f.app.Run(context.Background(), []string{"prompt", "--session", f.session.ID, "Fix the bug"})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(f.out.String())
	if !strings.HasPrefix(id, "run") {
		t.Fatalf("output = %q, want a run id", id)
	}
}

func TestPromptWaitJSONPrintsTheFinishedRun(t *testing.T) {
	f := newFixture(t)
	f.mock.SetHandler(func(context.Context, adapter.RunRequest, func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		return &adapter.RunResult{FinalOutput: "Tests pass."}, nil
	})

	err := f.app.Run(context.Background(), []string{"prompt", "--session", f.session.ID, "--wait", "--json", "Run the tests"})
	if err != nil {
		t.Fatal(err)
	}
	var run store.Run
	if err := json.Unmarshal(f.out.Bytes(), &run); err != nil {
		t.Fatalf("output is not a run: %v\n%s", err, f.out)
	}
	if run.Status != store.RunCompleted || run.FinalOutput != "Tests pass." {
		t.Fatalf("run = %+v", run)
	}
}

func TestPromptWaitTextPrintsFinalOutputAndFailsOnFailedRun(t *testing.T) {
	f := newFixture(t)
	f.mock.SetHandler(func(context.Context, adapter.RunRequest, func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		return &adapter.RunResult{FinalOutput: "partial"}, errors.New("agent crashed")
	})

	err := f.app.Run(context.Background(), []string{"prompt", "--session", f.session.ID, "--wait", "Do it"})
	if got := exitCode(err); got != ExitRunFailed {
		t.Fatalf("exit code = %d (err %v), want %d", got, err, ExitRunFailed)
	}
}

func TestWaitTimesOutWithExitCode124(t *testing.T) {
	f := newFixture(t)
	release := f.block(t, "late")
	defer release()
	run, err := f.client.StartPrompt(context.Background(), f.session.ID, "Slow")
	if err != nil {
		t.Fatal(err)
	}

	err = f.app.Run(context.Background(), []string{"wait", run.ID, "--timeout", "50ms"})
	if got := exitCode(err); got != ExitTimeout {
		t.Fatalf("exit code = %d (err %v), want %d", got, err, ExitTimeout)
	}
}

func TestWaitReportsCancelledRuns(t *testing.T) {
	f := newFixture(t)
	release := f.block(t, "never")
	defer release()
	ctx := context.Background()
	run, err := f.client.StartPrompt(ctx, f.session.ID, "Cancel me")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.CancelRun(ctx, run.ID); err != nil {
		t.Fatal(err)
	}

	err = f.app.Run(ctx, []string{"wait", "--json", run.ID})
	if got := exitCode(err); got != ExitRunCancelled {
		t.Fatalf("exit code = %d (err %v), want %d", got, err, ExitRunCancelled)
	}
	var out store.Run
	if json.Unmarshal(f.out.Bytes(), &out) != nil || out.Status != store.RunCancelled {
		t.Fatalf("output = %s", f.out)
	}
}

func TestRunReadPrintsOutputOrEvents(t *testing.T) {
	f := newFixture(t)
	f.mock.SetHandler(func(_ context.Context, _ adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		emit(adapter.StreamEvent{Kind: "tool_call", ToolName: "shell", ToolArgs: "go test"})
		return &adapter.RunResult{FinalOutput: "Final answer."}, nil
	})
	ctx := context.Background()
	run, err := f.client.SendPrompt(ctx, f.session.ID, "Go")
	if err != nil {
		t.Fatal(err)
	}

	if err := f.app.Run(ctx, []string{"run", "read", run.ID}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(f.out.String()); got != "Final answer." {
		t.Fatalf("text output = %q", got)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"run", "read", run.ID, "--events", "--json"}); err != nil {
		t.Fatal(err)
	}
	var evs []store.RunEvent
	if err := json.Unmarshal(f.out.Bytes(), &evs); err != nil {
		t.Fatalf("events output: %v\n%s", err, f.out)
	}
	kinds := map[string]bool{}
	for _, ev := range evs {
		kinds[ev.Kind] = true
	}
	if !kinds["tool_call"] {
		t.Fatalf("events = %+v", evs)
	}
}

func TestLsJSONListsSessionsAndActiveRuns(t *testing.T) {
	f := newFixture(t)
	release := f.block(t, "done")
	defer release()
	ctx := context.Background()
	run, err := f.client.StartPrompt(ctx, f.session.ID, "Busy")
	if err != nil {
		t.Fatal(err)
	}

	if err := f.app.Run(ctx, []string{"ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var listing Listing
	if err := json.Unmarshal(f.out.Bytes(), &listing); err != nil {
		t.Fatalf("ls output: %v\n%s", err, f.out)
	}
	if len(listing.Sessions) != 1 || listing.Sessions[0].ID != f.session.ID {
		t.Fatalf("sessions = %+v", listing.Sessions)
	}
	if got := listing.Sessions[0].State; got != attention.StateWorking {
		t.Fatalf("session state = %q, want working", got)
	}
	if len(listing.ActiveRuns) != 1 || listing.ActiveRuns[0].ID != run.ID {
		t.Fatalf("active runs = %+v", listing.ActiveRuns)
	}
	if listing.LockedWorktrees == nil || listing.PendingMerges == nil {
		t.Fatalf("empty lists must be [] not null: %s", f.out)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"ls"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), run.ID) || !strings.Contains(f.out.String(), "CLI") {
		t.Fatalf("text ls = %s", f.out)
	}
}

func TestSessionResolveAndReopen(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if err := f.app.Run(ctx, []string{"session", "resolve", f.session.ID, "--json"}); err != nil {
		t.Fatal(err)
	}
	var sess store.Session
	if err := json.Unmarshal(f.out.Bytes(), &sess); err != nil {
		t.Fatalf("resolve output: %v\n%s", err, f.out)
	}
	if sess.ID != f.session.ID || !sess.Resolved {
		t.Fatalf("session = %+v", sess)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var listing Listing
	if err := json.Unmarshal(f.out.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if got := listing.Sessions[0].State; got != attention.StateResolved {
		t.Fatalf("state after resolve = %q", got)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"session", "reopen", f.session.ID}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "reopened") {
		t.Fatalf("reopen output = %q", f.out)
	}
	if got, _, _ := f.client.GetSession(ctx, f.session.ID); got.Resolved {
		t.Fatal("session still resolved after reopen")
	}

	for _, args := range [][]string{{"session"}, {"session", "resolve"}, {"session", "close", f.session.ID}} {
		var exit *ExitError
		if err := f.app.Run(ctx, args); !errors.As(err, &exit) || exit.Code != ExitUsage {
			t.Fatalf("%v: err = %v, want usage error", args, err)
		}
	}
}

func TestDecideAnswersAndLsListsOpenDecisions(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	d, err := f.st.CreateDecision(ctx, &store.Decision{
		ProjectID: f.session.ProjectID, SessionID: f.session.ID, Role: store.RoleOrchestrator, Question: "Which database?",
		Options: []store.DecisionOption{{Label: "SQLite"}, {Label: "Postgres"}}, Recommended: 0,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := f.app.Run(ctx, []string{"ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var listing Listing
	if err := json.Unmarshal(f.out.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.OpenDecisions) != 1 || listing.OpenDecisions[0].ID != d.ID {
		t.Fatalf("open decisions = %+v", listing.OpenDecisions)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"ls"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"OPEN DECISIONS", d.ID, "Which database?", "1. SQLite (recommended)", "2. Postgres"} {
		if !strings.Contains(f.out.String(), want) {
			t.Fatalf("text ls lacks %q:\n%s", want, f.out)
		}
	}

	for _, args := range [][]string{{"decide"}, {"decide", d.ID}, {"decide", d.ID, "x"}, {"decide", d.ID, "0"}} {
		var exit *ExitError
		if err := f.app.Run(ctx, args); !errors.As(err, &exit) || exit.Code != ExitUsage {
			t.Fatalf("%v: err = %v, want usage error", args, err)
		}
	}

	f.out.Reset()
	// Options are numbered from 1 for people.
	if err := f.app.Run(ctx, []string{"decide", d.ID, "2", "--json"}); err != nil {
		t.Fatal(err)
	}
	var got store.Decision
	if err := json.Unmarshal(f.out.Bytes(), &got); err != nil {
		t.Fatalf("decide output: %v\n%s", err, f.out)
	}
	if got.Chosen == nil || *got.Chosen != 1 {
		t.Fatalf("decision = %+v", got)
	}
}

func TestLsShowsChecklistProgress(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.st.PutChecklist(ctx, &store.Checklist{SessionID: f.session.ID, Title: "Fix login", Steps: []store.ChecklistStep{
		{Text: "Reproduce", Status: store.StepDone}, {Text: "Write the fix", Status: store.StepActive}, {Text: "Test", Status: store.StepPending},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Run(ctx, []string{"ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var listing Listing
	if err := json.Unmarshal(f.out.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if c := listing.Sessions[0].Checklist; c == nil || c.Title != "Fix login" {
		t.Fatalf("checklist = %+v", c)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"ls"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "[1/3 Write the fix]") {
		t.Fatalf("text ls:\n%s", f.out)
	}
}

func TestLsOutsideAProjectNeedsAll(t *testing.T) {
	f := newFixture(t)
	f.app.Cwd = t.TempDir()
	if err := f.app.Run(context.Background(), []string{"ls"}); err == nil {
		t.Fatal("ls outside a project should fail without --all")
	}
	if err := f.app.Run(context.Background(), []string{"ls", "--all", "--json"}); err != nil {
		t.Fatal(err)
	}
}

func TestEventsStreamsNDJSONForOneRun(t *testing.T) {
	f := newFixture(t)
	release := f.block(t, "done")
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pr, pw := io.Pipe()
	f.app.Out = pw
	run, err := f.client.StartPrompt(context.Background(), f.session.ID, "Stream")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- f.app.Run(ctx, []string{"events", "--run", run.ID, "--json"})
		pw.Close()
	}()
	// Give the stream a moment to connect, then let the run finish.
	time.Sleep(100 * time.Millisecond)
	release()

	scanner := bufio.NewScanner(pr)
	deadline := time.After(5 * time.Second)
	lines := make(chan string)
	go func() {
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()
	for {
		select {
		case <-deadline:
			t.Fatal("no run.status completed event")
		case line, ok := <-lines:
			if !ok {
				t.Fatal("stream ended early")
			}
			var env events.Envelope
			if err := json.Unmarshal([]byte(line), &env); err != nil {
				t.Fatalf("line is not an envelope: %q", line)
			}
			if env.RunID != run.ID {
				t.Fatalf("event for another run: %q", line)
			}
			if env.Type == "run.status" && strings.Contains(line, `"completed"`) {
				cancel()
				go func() {
					for range lines {
					}
				}()
				if err := <-done; err != nil {
					t.Fatalf("events returned %v after cancel", err)
				}
				return
			}
		}
	}
}

func TestUsageErrors(t *testing.T) {
	f := newFixture(t)
	for _, args := range [][]string{
		{"prompt", "no session"},
		{"prompt", "--session", f.session.ID},
		{"run"},
		{"run", "read"},
		{"wait"},
	} {
		if err := f.app.Run(context.Background(), args); exitCode(err) != ExitUsage {
			t.Errorf("%v: exit %d (err %v), want usage error", args, exitCode(err), err)
		}
	}
}

func TestParseFlagsStopsAtDoubleDash(t *testing.T) {
	fs := flag.NewFlagSet("prompt", flag.ContinueOnError)
	session := fs.String("session", "", "")
	wait := fs.Bool("wait", false, "")
	positional, err := parseFlags(fs, []string{"--session", "ses_1", "--", "fix", "--wait", "--unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if *session != "ses_1" || *wait {
		t.Fatalf("session=%q wait=%v", *session, *wait)
	}
	if strings.Join(positional, " ") != "fix --wait --unknown" {
		t.Fatalf("positional = %q", positional)
	}
}

func TestProjectForDirPicksTheDeepestRootThroughSymlinks(t *testing.T) {
	realRoot := t.TempDir()
	inner := filepath.Join(realRoot, "inner")
	if err := os.MkdirAll(filepath.Join(inner, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "a-much-longer-symlinked-path-to-the-root")
	if err := os.Symlink(realRoot, link); err != nil {
		t.Fatal(err)
	}
	outer := &store.Project{ID: "outer", RootPath: link}
	innerProj := &store.Project{ID: "inner", RootPath: inner}
	for _, order := range [][]*store.Project{{outer, innerProj}, {innerProj, outer}} {
		if got := projectForDir(order, filepath.Join(inner, "pkg")); got == nil || got.ID != "inner" {
			t.Fatalf("got %+v, want the nested project", got)
		}
	}
}

func TestStrayArgumentsAndNegativeTimeoutsAreUsageErrors(t *testing.T) {
	f := newFixture(t)
	for _, args := range [][]string{
		{"ls", "extra"},
		{"events", f.session.ID},
		{"wait", "run_1", "--timeout", "-1s"},
		{"prompt", "--session", f.session.ID, "--wait", "--timeout", "-1s", "hi"},
	} {
		if err := f.app.Run(context.Background(), args); exitCode(err) != ExitUsage {
			t.Errorf("%v: exit %d (err %v), want usage error", args, exitCode(err), err)
		}
	}
}

func TestForkStartsSideQuestsAndCheckpointForks(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if err := f.app.Run(ctx, []string{"fork", f.session.ID, "--title", "Check the flaky test"}); err != nil {
		t.Fatal(err)
	}
	if out := f.out.String(); !strings.Contains(out, "side quest") || !strings.Contains(out, "Check the flaky test") {
		t.Fatalf("side quest output = %q", out)
	}

	workspaces, err := f.client.ListWorkspaces(ctx, f.session.ProjectID)
	if err != nil || len(workspaces) == 0 {
		t.Fatalf("workspaces = %v, %v", workspaces, err)
	}
	cp, err := f.client.CreateCheckpoint(ctx, workspaces[0].ID, "before")
	if err != nil {
		t.Fatal(err)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"fork", f.session.ID, "--from", cp.ID, "--json"}); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Session   *store.Session   `json:"session"`
		Workspace *store.Workspace `json:"workspace"`
	}
	if err := json.Unmarshal(f.out.Bytes(), &got); err != nil {
		t.Fatalf("fork output: %v\n%s", err, f.out)
	}
	if got.Session.ParentSessionID != f.session.ID || got.Session.ForkCheckpointID != cp.ID || got.Workspace == nil {
		t.Fatalf("fork = %+v", got)
	}

	for _, args := range [][]string{{"fork"}, {"fork", "a", "b"}} {
		var exit *ExitError
		if err := f.app.Run(ctx, args); !errors.As(err, &exit) || exit.Code != ExitUsage {
			t.Fatalf("%v: err = %v, want usage error", args, err)
		}
	}
}

func TestInstructionsShowEditAndHistory(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if err := f.app.Run(ctx, []string{"instructions", "show"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "No instructions") {
		t.Fatalf("empty show = %q", f.out)
	}

	// From a file argument, as a script would.
	path := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(path, []byte("Goal: ship v2.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"instructions", "edit", "--file", path}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "version 1") {
		t.Fatalf("edit output = %q", f.out)
	}

	// From standard input.
	f.app.In = strings.NewReader("Goal: ship v2.\nUse British English.\n")
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"instructions", "edit", "--file", "-"}); err != nil {
		t.Fatal(err)
	}

	// Through the editor, which sees the current text.
	var seen string
	f.app.Editor = func(_ context.Context, file string) error {
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		seen = string(b)
		return os.WriteFile(file, append(b, []byte("Keep PRs small.\n")...), 0o644)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"instructions", "edit"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seen, "British English") || !strings.Contains(f.out.String(), "version 3") {
		t.Fatalf("editor saw %q; output %q", seen, f.out)
	}

	// An editor that changes nothing saves nothing.
	f.app.Editor = func(context.Context, string) error { return nil }
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"instructions", "edit"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "unchanged") {
		t.Fatalf("no-op edit output = %q", f.out)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"instructions", "show", "--version", "1", "--json"}); err != nil {
		t.Fatal(err)
	}
	var in store.Instructions
	if err := json.Unmarshal(f.out.Bytes(), &in); err != nil || in.Version != 1 || in.Body != "Goal: ship v2." {
		t.Fatalf("show v1 = %+v, %v (%s)", in, err, f.out)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"instructions", "history"}); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(f.out.String(), "\n"); lines != 3 {
		t.Fatalf("history has %d lines:\n%s", lines, f.out)
	}

	for _, args := range [][]string{{"instructions"}, {"instructions", "wipe"}, {"instructions", "show", "extra"}} {
		var exit *ExitError
		if err := f.app.Run(ctx, args); !errors.As(err, &exit) || exit.Code != ExitUsage {
			t.Fatalf("%v: err = %v, want usage error", args, err)
		}
	}
}

func TestChatTalksToTheProjectCoordinator(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// With no message it prints the chat and its recent session updates.
	if err := f.app.Run(ctx, []string{"chat"}); err != nil {
		t.Fatal(err)
	}
	if out := f.out.String(); !strings.Contains(out, "Project chat") || !strings.Contains(out, "No session updates") {
		t.Fatalf("chat output = %q", out)
	}
	if _, err := f.st.CreateReport(ctx, &store.SessionReport{SessionID: f.session.ID, Kind: store.ReportTurnFinished, Summary: "Tests pass."}); err != nil {
		t.Fatal(err)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"chat"}); err != nil {
		t.Fatal(err)
	}
	if out := f.out.String(); !strings.Contains(out, "CLI") || !strings.Contains(out, "Tests pass.") {
		t.Fatalf("chat updates = %q", out)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"chat", "--wait", "what is going on?"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "what is going on?") {
		t.Fatalf("chat reply = %q", f.out)
	}
}

func TestChatChoosesOrchestratorAndModel(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if err := f.app.Run(ctx, []string{"chat", "--orchestrator", "claude", "--model", "claude-fable-5-2", "--json"}); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Session *store.Session `json:"session"`
	}
	if err := json.Unmarshal(f.out.Bytes(), &out); err != nil {
		t.Fatalf("chat json = %v\n%s", err, f.out)
	}
	if out.Session == nil || out.Session.OrchestratorAgent != "claude" || out.Session.OrchestratorModel != "claude-fable-5-2" {
		t.Fatalf("session = %+v", out.Session)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"chat", "--model", "claude-other", "--json"}); err != nil {
		t.Fatal(err)
	}
	out.Session = nil
	if err := json.Unmarshal(f.out.Bytes(), &out); err != nil {
		t.Fatalf("chat json = %v\n%s", err, f.out)
	}
	if out.Session == nil || out.Session.OrchestratorAgent != "claude" || out.Session.OrchestratorModel != "claude-other" {
		t.Fatalf("session = %+v", out.Session)
	}

	if err := f.app.Run(ctx, []string{"chat", "--orchestrator", "missing"}); err == nil {
		t.Fatal("expected unknown orchestrator error")
	}
}

func TestChatSelectsOrchestratorAndModel(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if err := f.app.Run(ctx, []string{"chat", "--orchestrator", "claude", "--model", "claude-fable-5-2"}); err != nil {
		t.Fatal(err)
	}
	chat, err := f.client.ProjectChat(ctx, f.session.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if chat.OrchestratorAgent != "claude" || chat.OrchestratorModel != "claude-fable-5-2" {
		t.Fatalf("chat orchestrator = %s/%s, want claude/claude-fable-5-2", chat.OrchestratorAgent, chat.OrchestratorModel)
	}

	if err := f.app.Run(ctx, []string{"chat", "--model", "custom-model"}); err != nil {
		t.Fatal(err)
	}
	chat, err = f.client.ProjectChat(ctx, f.session.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if chat.OrchestratorAgent != "claude" || chat.OrchestratorModel != "custom-model" {
		t.Fatalf("model-only switch = %s/%s, want claude/custom-model", chat.OrchestratorAgent, chat.OrchestratorModel)
	}
}

func TestPRCommandsTurnWatchingOnAndManageWatches(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	var exit *ExitError
	if err := f.app.Run(ctx, []string{"pr", "watch", f.session.ID, "acme/app#12"}); err == nil || errors.As(err, &exit) {
		t.Fatalf("watch before opting in: err = %v, want a daemon error", err)
	}
	if err := f.app.Run(ctx, []string{"pr", "on"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "on") {
		t.Fatalf("on output = %q", f.out)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"pr", "watch", f.session.ID, "https://github.com/acme/app/pull/12"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "acme/app#12") {
		t.Fatalf("watch output = %q", f.out)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"pr", "ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var watches []store.PRWatch
	if err := json.Unmarshal(f.out.Bytes(), &watches); err != nil || len(watches) != 1 || watches[0].SessionID != f.session.ID {
		t.Fatalf("ls = %+v, %v (%s)", watches, err, f.out)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"pr", "unwatch", watches[0].ID}); err != nil {
		t.Fatal(err)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"pr", "ls"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "No pull requests") {
		t.Fatalf("ls after unwatch = %q", f.out)
	}
	if err := f.app.Run(ctx, []string{"pr", "off"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"pr"}, {"pr", "maybe"}, {"pr", "watch", "only-one"}} {
		if err := f.app.Run(ctx, args); !errors.As(err, &exit) || exit.Code != ExitUsage {
			t.Fatalf("%v: err = %v, want usage error", args, err)
		}
	}
}

func TestSnoozeAndPauseCommands(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if err := f.app.Run(ctx, []string{"session", "snooze", f.session.ID, "2h", "--json"}); err != nil {
		t.Fatal(err)
	}
	var sess store.Session
	if err := json.Unmarshal(f.out.Bytes(), &sess); err != nil || sess.SnoozedUntil == nil || time.Until(*sess.SnoozedUntil) < 119*time.Minute {
		t.Fatalf("snoozed = %+v, %v", sess, err)
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"ls"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "snoozed") {
		t.Fatalf("ls = %s", f.out)
	}
	f.out.Reset()
	until := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	if err := f.app.Run(ctx, []string{"session", "snooze", f.session.ID, until}); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Run(ctx, []string{"session", "unsnooze", f.session.ID}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := f.client.GetSession(ctx, f.session.ID); got.SnoozedUntil != nil {
		t.Fatal("still snoozed")
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"pause"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "paused") {
		t.Fatalf("pause output = %q", f.out)
	}
	if err := f.app.Run(ctx, []string{"prompt", "--session", f.session.ID, "hi"}); err == nil {
		t.Fatal("prompt accepted while paused")
	}
	f.out.Reset()
	if err := f.app.Run(ctx, []string{"resume"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "resumed") {
		t.Fatalf("resume output = %q", f.out)
	}

	for _, args := range [][]string{{"session", "snooze", f.session.ID}, {"session", "snooze", f.session.ID, "whenever"}, {"pause", "extra"}} {
		var exit *ExitError
		if err := f.app.Run(ctx, args); !errors.As(err, &exit) || exit.Code != ExitUsage {
			t.Fatalf("%v: err = %v, want usage error", args, err)
		}
	}
}

func TestOutputsCommands(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(src, []byte("# Notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := f.app.Run(ctx, []string{"outputs", "put", "reports/notes.md", src}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "saved reports/notes.md (8 bytes)") {
		t.Fatalf("put = %q", f.out)
	}
	f.out.Reset()
	f.app.In = strings.NewReader("from stdin")
	if err := f.app.Run(ctx, []string{"outputs", "put", "stdin.txt", "-"}); err != nil {
		t.Fatal(err)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"outputs"}); err != nil {
		t.Fatal(err)
	}
	ls := f.out.String()
	if !strings.Contains(ls, "reports/notes.md") || !strings.Contains(ls, "stdin.txt") || !strings.Contains(ls, "Folder: ") {
		t.Fatalf("ls = %s", ls)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"outputs", "ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var listed []store.Output
	if err := json.Unmarshal(f.out.Bytes(), &listed); err != nil || len(listed) != 2 {
		t.Fatalf("json = %s, %v", f.out, err)
	}

	f.out.Reset()
	if err := f.app.Run(ctx, []string{"outputs", "get", "reports/notes.md"}); err != nil {
		t.Fatal(err)
	}
	if f.out.String() != "# Notes\n" {
		t.Fatalf("get to stdout = %q", f.out)
	}
	dst := filepath.Join(t.TempDir(), "copy.md")
	if err := f.app.Run(ctx, []string{"outputs", "get", "reports/notes.md", "-o", dst}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "# Notes\n" {
		t.Fatalf("get to file = %q", got)
	}

	if err := f.app.Run(ctx, []string{"outputs", "rm", "stdin.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Run(ctx, []string{"outputs", "get", "stdin.txt"}); err == nil {
		t.Fatal("removed output still readable")
	}
	if err := f.app.Run(ctx, []string{"outputs", "bogus"}); err == nil {
		t.Fatal("bogus subcommand accepted")
	}
}
