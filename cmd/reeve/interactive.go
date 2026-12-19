package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/stuart/reeve/internal/client"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/store"
)

// leaseEnder returns an interactive lease: it checkpoints a worktree's
// changes and releases its lock, or releases an attached session.
type leaseEnder interface {
	EndInteractive(ctx context.Context, workspaceID, leaseID string) (*store.Checkpoint, error)
}

// interactiveLocker takes and returns interactive leases. *client.Client
// (through a running daemon) and *coordinator.Coordinator (standalone) both
// satisfy it.
type interactiveLocker interface {
	leaseEnder
	BeginInteractive(ctx context.Context, workspaceID string) (*store.InteractiveLease, error)
	BeginAttach(ctx context.Context, id string) (*store.InteractiveLease, error)
}

// terminateGrace is how long a forwarded SIGTERM or SIGHUP has to end the
// interactive command before it is killed.
const terminateGrace = 5 * time.Second

// runInteractive takes a lease with begin and, while it is held, runs the
// command built by newCmd in the lease's directory, attached to this
// terminal. On exit (normal, failed or signalled) ender checkpoints any
// changes and releases the lease.
//
// SIGINT on sigs is ignored, since the terminal already delivers Ctrl-C to
// the command. SIGTERM and SIGHUP are forwarded to it. The command's own
// exit status is not treated as an error.
func runInteractive(ctx context.Context, begin func(context.Context) (*store.InteractiveLease, error), ender leaseEnder, newCmd func(*store.InteractiveLease) (*exec.Cmd, error), sigs <-chan os.Signal, log io.Writer) (err error) {
	lease, err := begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		// Release even when ctx is cancelled.
		endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		cp, endErr := ender.EndInteractive(endCtx, lease.WorkspaceID, lease.ID)
		switch {
		case endErr != nil:
			err = errors.Join(err, fmt.Errorf("release %s: %w", leaseSubject(lease), endErr))
			return
		case cp != nil:
			fmt.Fprintf(log, "reeve: saved your changes in %s as checkpoint %s\n", lease.WorkspaceName, cp.ID)
		case lease.SessionID == "":
			fmt.Fprintf(log, "reeve: no changes in %s\n", lease.WorkspaceName)
		}
		fmt.Fprintf(log, "reeve: released %s\n", leaseSubject(lease))
	}()

	if lease.SessionID != "" {
		fmt.Fprintf(log, "reeve: holding %s so no orchestrator turn runs until you exit\n", leaseSubject(lease))
	} else {
		fmt.Fprintf(log, "reeve: holding the write lock on %s until you exit\n", lease.WorkspaceName)
	}
	cmd, err := newCmd(lease)
	if err != nil {
		return err
	}
	cmd.Dir = lease.Path
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, "REEVE_WORKSPACE="+lease.WorkspaceName, "REEVE_INTERACTIVE_LEASE="+lease.ID)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", cmd.Path, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var waitErr error
wait:
	for {
		select {
		case waitErr = <-done:
			break wait
		case sig := <-sigs:
			if sig == syscall.SIGINT {
				continue
			}
			_ = cmd.Process.Signal(sig)
			select {
			case waitErr = <-done:
			case <-time.After(terminateGrace):
				_ = cmd.Process.Kill()
				waitErr = <-done
			}
			break wait
		}
	}
	var exitErr *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		return waitErr
	}
	return nil
}

// interactiveLockerFor returns the daemon's API when a daemon is running,
// and otherwise the in-process coordinator. In the standalone case this
// process holds the database lock until release is called, so a daemon
// started meanwhile does not treat the open session as interrupted.
func interactiveLockerFor(coord *coordinator.Coordinator) (interactiveLocker, func(), error) {
	release, standalone, err := store.AcquireDaemonLock(coord.Config().Daemon.DBPath)
	if err != nil {
		return nil, release, err
	}
	if standalone {
		return coord, release, nil
	}
	token, err := coord.Config().Daemon.ReadAPIToken()
	if err != nil {
		return nil, release, err
	}
	return client.New("http://" + coord.Config().Daemon.Listen).WithToken(token), release, nil
}

// interactiveSignals catches the signals runInteractive handles, so Ctrl-C
// reaches only the interactive command and not this process.
func interactiveSignals() (<-chan os.Signal, func()) {
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	return sigs, func() { signal.Stop(sigs) }
}

// userShell is $SHELL, or /bin/sh when it is unset.
func userShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	return "/bin/sh"
}

// leaseSubject names what a lease holds, for messages.
func leaseSubject(lease *store.InteractiveLease) string {
	if lease.SessionID != "" {
		return "session " + lease.SessionID
	}
	return lease.WorkspaceName
}

// cmdWorktreeShell opens the user's shell in a worktree under its write lock.
func cmdWorktreeShell(ctx context.Context, coord *coordinator.Coordinator, ws *store.Workspace) error {
	locker, release, err := interactiveLockerFor(coord)
	defer release()
	if err != nil {
		return err
	}
	sigs, stop := interactiveSignals()
	defer stop()
	begin := func(ctx context.Context) (*store.InteractiveLease, error) { return locker.BeginInteractive(ctx, ws.ID) }
	return runInteractive(ctx, begin, locker, func(*store.InteractiveLease) (*exec.Cmd, error) {
		return attachedCmd(exec.Command(userShell())), nil
	}, sigs, os.Stderr)
}

// cmdAttach resumes a session's orchestrator, or a worker run, in its CLI's
// interactive mode. The command is built from this process's own agent
// configuration, so it runs the same binary the daemon would.
func cmdAttach(ctx context.Context, coord *coordinator.Coordinator, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: reeve attach <session_id|run_id>")
	}
	locker, release, err := interactiveLockerFor(coord)
	defer release()
	if err != nil {
		return err
	}
	sigs, stop := interactiveSignals()
	defer stop()
	begin := func(ctx context.Context) (*store.InteractiveLease, error) { return locker.BeginAttach(ctx, args[0]) }
	return runInteractive(ctx, begin, locker, func(lease *store.InteractiveLease) (*exec.Cmd, error) {
		cmd, err := coord.InteractiveCommand(lease)
		if err != nil {
			return nil, err
		}
		return attachedCmd(cmd), nil
	}, sigs, os.Stderr)
}

// attachedCmd connects cmd to this terminal.
func attachedCmd(cmd *exec.Cmd) *exec.Cmd {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd
}
