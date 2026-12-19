package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/store"
)

type fakeLocker struct {
	path     string
	beginErr error
	ended    []string
	cp       *store.Checkpoint
}

func (f *fakeLocker) BeginInteractive(_ context.Context, workspaceID string) (*store.InteractiveLease, error) {
	if f.beginErr != nil {
		return nil, f.beginErr
	}
	return &store.InteractiveLease{ID: "interactive_1", WorkspaceID: workspaceID, WorkspaceName: "wt/x", Path: f.path}, nil
}

func (f *fakeLocker) EndInteractive(_ context.Context, workspaceID, leaseID string) (*store.Checkpoint, error) {
	f.ended = append(f.ended, workspaceID+"/"+leaseID)
	return f.cp, nil
}

func (f *fakeLocker) beginFor(workspaceID string) func(context.Context) (*store.InteractiveLease, error) {
	return func(ctx context.Context) (*store.InteractiveLease, error) {
		return f.BeginInteractive(ctx, workspaceID)
	}
}

func sh(script string) func(*store.InteractiveLease) (*exec.Cmd, error) {
	return func(*store.InteractiveLease) (*exec.Cmd, error) { return exec.Command("sh", "-c", script), nil }
}

func TestRunInteractiveRunsInTheWorktreeAndReleases(t *testing.T) {
	dir := t.TempDir()
	locker := &fakeLocker{path: dir, cp: &store.Checkpoint{ID: "chk_1", DiffStat: "1 file changed"}}
	var log bytes.Buffer
	err := runInteractive(context.Background(), locker.beginFor("ws_1"), locker, sh(`pwd > here.txt; echo "$REEVE_WORKSPACE" >> here.txt`), nil, &log)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "here.txt"))
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(dir)
	if lines := strings.Fields(string(got)); len(lines) != 2 || (lines[0] != dir && lines[0] != real) || lines[1] != "wt/x" {
		t.Fatalf("ran with %q", got)
	}
	if len(locker.ended) != 1 || locker.ended[0] != "ws_1/interactive_1" {
		t.Fatalf("ended = %v", locker.ended)
	}
	if !strings.Contains(log.String(), "chk_1") {
		t.Fatalf("log should name the checkpoint: %s", log.String())
	}
}

func TestRunInteractiveRefusesWhenLocked(t *testing.T) {
	dir := t.TempDir()
	locker := &fakeLocker{path: dir, beginErr: store.ErrWorkspaceLock}
	err := runInteractive(context.Background(), locker.beginFor("ws_1"), locker, sh("touch ran"), nil, &bytes.Buffer{})
	if !errors.Is(err, store.ErrWorkspaceLock) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); !os.IsNotExist(err) {
		t.Fatal("the command must not run without the lock")
	}
	if len(locker.ended) != 0 {
		t.Fatalf("nothing to release, ended = %v", locker.ended)
	}
}

func TestRunInteractiveReleasesWhenTheCommandCannotStart(t *testing.T) {
	locker := &fakeLocker{path: t.TempDir()}
	start := func(*store.InteractiveLease) (*exec.Cmd, error) { return exec.Command("/nonexistent/reeve-shell"), nil }
	if err := runInteractive(context.Background(), locker.beginFor("ws_1"), locker, start, nil, &bytes.Buffer{}); err == nil {
		t.Fatal("expected a start error")
	}
	if len(locker.ended) != 1 {
		t.Fatalf("lock not released: %v", locker.ended)
	}
}

func TestRunInteractiveIgnoresInterruptAndForwardsTerminate(t *testing.T) {
	locker := &fakeLocker{path: t.TempDir()}
	sigs := make(chan os.Signal, 2)
	sigs <- syscall.SIGINT // left to the terminal's foreground process
	sigs <- syscall.SIGTERM
	done := make(chan error, 1)
	go func() {
		done <- runInteractive(context.Background(), locker.beginFor("ws_1"), locker, sh("sleep 30"), sigs, &bytes.Buffer{})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("SIGTERM did not end the session")
	}
	if len(locker.ended) != 1 {
		t.Fatalf("lock not released after SIGTERM: %v", locker.ended)
	}
}

func TestRunInteractiveTreatsANonZeroExitAsNormal(t *testing.T) {
	locker := &fakeLocker{path: t.TempDir()}
	if err := runInteractive(context.Background(), locker.beginFor("ws_1"), locker, sh("exit 3"), nil, &bytes.Buffer{}); err != nil {
		t.Fatalf("a shell's exit status is not a Reeve error: %v", err)
	}
}

func TestRunInteractiveReleasesWhenTheCommandCannotBeBuilt(t *testing.T) {
	locker := &fakeLocker{path: t.TempDir()}
	build := func(*store.InteractiveLease) (*exec.Cmd, error) { return nil, errors.New("agent cannot resume") }
	if err := runInteractive(context.Background(), locker.beginFor("ws_1"), locker, build, nil, &bytes.Buffer{}); err == nil {
		t.Fatal("expected the build error")
	}
	if len(locker.ended) != 1 {
		t.Fatalf("lock not released: %v", locker.ended)
	}
}

func TestRunInteractiveKeepsTheCommandsOwnEnvironment(t *testing.T) {
	dir := t.TempDir()
	locker := &fakeLocker{path: dir}
	build := func(*store.InteractiveLease) (*exec.Cmd, error) {
		cmd := exec.Command("sh", "-c", `echo "$AGENT_KEY $REEVE_INTERACTIVE_LEASE" > env.txt`)
		cmd.Env = append(os.Environ(), "AGENT_KEY=k")
		return cmd, nil
	}
	if err := runInteractive(context.Background(), locker.beginFor("ws_1"), locker, build, nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "env.txt"))
	if strings.TrimSpace(string(got)) != "k interactive_1" {
		t.Fatalf("env = %q", got)
	}
}
