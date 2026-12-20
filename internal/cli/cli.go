// Package cli implements Reeve's scriptable subcommands (ls, events, prompt,
// run read, wait). They talk to a running reeved over its HTTP/SSE API and
// never open the database themselves.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/stuart/reeve/internal/attention"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/store"
)

// Exit codes returned through ExitError. Any other error exits with 1.
const (
	ExitGeneral      = 1
	ExitRunFailed    = 2
	ExitRunCancelled = 3
	ExitUsage        = 64
	ExitTimeout      = 124
)

// ExitError carries the process exit code for a failed command.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }
func (e *ExitError) Unwrap() error { return e.Err }

func usageError(format string, args ...any) error {
	return &ExitError{Code: ExitUsage, Err: fmt.Errorf(format, args...)}
}

// Daemon is the part of the daemon API these commands use. *client.Client
// satisfies it.
type Daemon interface {
	ListProjects(ctx context.Context) ([]*store.Project, error)
	ListSessions(ctx context.Context, projectID string) ([]*store.Session, error)
	ListWorkspaces(ctx context.Context, projectID string) ([]*store.Workspace, error)
	ListMerges(ctx context.Context, projectID, status string) ([]*store.PendingMerge, error)
	ListActiveRuns(ctx context.Context) ([]*store.Run, error)
	StartPrompt(ctx context.Context, sessionID, prompt string) (*store.Run, error)
	GetRun(ctx context.Context, runID string) (*store.Run, error)
	ListRunEvents(ctx context.Context, runID string) ([]*store.RunEvent, error)
	WaitRun(ctx context.Context, runID string, interval time.Duration) (*store.Run, error)
	StreamEvents(ctx context.Context, sessionID string) (<-chan events.Envelope, error)
	GetSession(ctx context.Context, sessionID string) (*store.Session, []*store.Run, error)
	ResolveSession(ctx context.Context, sessionID string, resolved bool) (*store.Session, error)
	ForkSession(ctx context.Context, sessionID, title, checkpointID string) (*store.Session, *store.Workspace, error)
	GetInstructions(ctx context.Context, projectID string, version int) (*store.Instructions, error)
	UpdateInstructions(ctx context.Context, projectID, body string, baseVersion int) (*store.Instructions, error)
	ListInstructionVersions(ctx context.Context, projectID string) ([]*store.Instructions, error)
	ProjectChat(ctx context.Context, projectID string) (*store.Session, error)
	SwitchOrchestrator(ctx context.Context, sessionID, agent, model string) (*store.Session, error)
	ListReports(ctx context.Context, projectID string, limit int) ([]*store.SessionReport, error)
	SetPRWatching(ctx context.Context, projectID string, enabled bool) (*store.Project, error)
	WatchPR(ctx context.Context, sessionID, pr string) (*store.PRWatch, error)
	UnwatchPR(ctx context.Context, watchID string) (*store.PRWatch, error)
	ListPRWatches(ctx context.Context, projectID string, activeOnly bool) ([]*store.PRWatch, error)
	SnoozeSession(ctx context.Context, sessionID string, until *time.Time) (*store.Session, error)
	PauseProject(ctx context.Context, projectID string, paused bool) (*store.Project, error)
	ListOutputs(ctx context.Context, projectID string) (outputs []*store.Output, dir string, err error)
	DownloadOutput(ctx context.Context, projectID, path string) ([]byte, error)
	UploadOutput(ctx context.Context, projectID, path string, content []byte) (*store.Output, error)
	DeleteOutput(ctx context.Context, projectID, path string) error
	ListDecisions(ctx context.Context, projectID, status string) ([]*store.Decision, error)
	AnswerDecision(ctx context.Context, decisionID string, option int) (*store.Decision, error)
	Attention(ctx context.Context) (attention.Snapshot, error)
	Checklist(ctx context.Context, sessionID string) (*store.Checklist, error)
	ListTemplates(ctx context.Context, projectID string) ([]config.NamedTemplate, error)
	RenderTemplate(ctx context.Context, projectID, name, extra, workspaceName string) (string, error)
}

// App runs the scriptable commands against a daemon.
type App struct {
	Daemon Daemon
	Out    io.Writer
	// Cwd selects the project for `ls` without --all.
	Cwd string
	// PollInterval is how often waits check a run; zero means 500ms.
	PollInterval time.Duration
	// In is read by commands given "-" for a file.
	In io.Reader
	// Editor opens a file for the user to edit and returns once they close it.
	Editor func(ctx context.Context, path string) error
}

// Commands lists the top-level commands App.Run handles.
var Commands = []string{"ls", "session", "fork", "instructions", "chat", "pr", "outputs", "pause", "resume", "decide", "events", "prompt", "run", "wait", "template"}

// Handles reports whether App.Run handles the top-level command.
func Handles(command string) bool {
	for _, c := range Commands {
		if c == command {
			return true
		}
	}
	return false
}

// Run executes one command, args[0] being its name.
func (a *App) Run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usageError("missing command")
	}
	rest := args[1:]
	switch args[0] {
	case "ls":
		return a.ls(ctx, rest)
	case "session":
		return a.session(ctx, rest)
	case "fork":
		return a.fork(ctx, rest)
	case "instructions":
		return a.instructions(ctx, rest)
	case "chat":
		return a.chat(ctx, rest)
	case "pr":
		return a.pr(ctx, rest)
	case "outputs":
		return a.outputs(ctx, rest)
	case "pause", "resume":
		return a.pause(ctx, args[0] == "pause", rest)
	case "decide":
		return a.decide(ctx, rest)
	case "events":
		return a.events(ctx, rest)
	case "prompt":
		return a.prompt(ctx, rest)
	case "run":
		if len(rest) == 0 || rest[0] != "read" {
			return usageError("usage: reeve run read <run_id> [--events] [--json]")
		}
		return a.runRead(ctx, rest[1:])
	case "wait":
		return a.wait(ctx, rest)
	case "template":
		return a.template(ctx, rest)
	default:
		return usageError("unknown command %q", args[0])
	}
}

func (a *App) pollInterval() time.Duration {
	if a.PollInterval > 0 {
		return a.PollInterval
	}
	return 500 * time.Millisecond
}

// parseFlags parses flags that may appear before or after positional
// arguments, and returns the positionals.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	// Everything after "--" is positional, flags included.
	var rest []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, rest = args[:i], args[i+1:]
	}
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, usageError("%s: %v", fs.Name(), err)
		}
		args = fs.Args()
		if len(args) == 0 {
			return append(positional, rest...), nil
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
}

// waitForRun waits until the run finishes or timeout passes (zero means no
// limit) and maps the outcome to an exit code.
func (a *App) waitForRun(ctx context.Context, runID string, timeout time.Duration) (*store.Run, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	run, err := a.Daemon.WaitRun(ctx, runID, a.pollInterval())
	if errors.Is(err, context.DeadlineExceeded) && timeout > 0 {
		return run, &ExitError{Code: ExitTimeout, Err: fmt.Errorf("run %s did not finish within %s", runID, timeout)}
	}
	if err != nil {
		return run, fmt.Errorf("run %s: %w", runID, err)
	}
	return run, nil
}

// runOutcome turns a finished run's status into an exit error.
func runOutcome(run *store.Run) error {
	switch run.Status {
	case store.RunFailed:
		msg := run.ErrorText
		if msg == "" {
			msg = "run failed"
		}
		return &ExitError{Code: ExitRunFailed, Err: fmt.Errorf("run %s failed: %s", run.ID, msg)}
	case store.RunCancelled:
		return &ExitError{Code: ExitRunCancelled, Err: fmt.Errorf("run %s was cancelled", run.ID)}
	}
	return nil
}
