package adapter

import (
	"bufio"
	"context"
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func startGroup(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	return cmd
}

func TestProcessStartTimeStable(t *testing.T) {
	cmd := startGroup(t, "sleep", "30")
	pid := cmd.Process.Pid
	killed := false
	t.Cleanup(func() {
		if !killed {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})

	first, err := ProcessStartTime(context.Background(), pid)
	if err != nil {
		t.Fatalf("first call: %v", err)
	}
	if first == "" {
		t.Fatal("empty start time")
	}
	second, err := ProcessStartTime(context.Background(), pid)
	if err != nil {
		t.Fatalf("second call: %v", err)
	}
	if first != second {
		t.Fatalf("start time not stable: %q vs %q", first, second)
	}

	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	killed = true
	if _, err := ProcessStartTime(context.Background(), pid); err == nil {
		t.Fatal("expected error for exited process")
	}
}

func TestProcessStartTimeUnknownPID(t *testing.T) {
	if _, err := ProcessStartTime(context.Background(), 1<<22+12345); err == nil {
		t.Fatal("expected error for unknown pid")
	}
}

func TestTerminateGroupKillsChildren(t *testing.T) {
	cmd := startGroup(t, "sh", "-c", "sleep 30 & wait")
	pid := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })

	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	if err := TerminateGroup(pid, 200*time.Millisecond); err != nil {
		t.Fatalf("TerminateGroup: %v", err)
	}
	select {
	case <-waited:
	case <-time.After(2 * time.Second):
		t.Fatal("process group still running after TerminateGroup")
	}
}

// A group member that ignores SIGTERM must still be killed when the leader
// exits on SIGTERM.
func TestTerminateGroupKillsMemberIgnoringTerm(t *testing.T) {
	cmd := exec.Command("sh", "-c", `(trap "" TERM; echo ready; exec sleep 30) & wait`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })

	// Wait until the member has installed its SIGTERM ignore.
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("read readiness: %q, %v", line, err)
	}

	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	if err := TerminateGroup(pid, 200*time.Millisecond); err != nil {
		t.Fatalf("TerminateGroup: %v", err)
	}
	select {
	case <-waited:
	case <-time.After(2 * time.Second):
		t.Fatal("group leader still running after TerminateGroup")
	}

	// The orphaned member is reaped by init; allow it a moment.
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(-pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process group %d still has members after TerminateGroup (kill 0: %v)", pid, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTerminateGroupMissingProcess(t *testing.T) {
	if err := TerminateGroup(1<<22+12345, 50*time.Millisecond); err != nil {
		t.Fatalf("missing process should not error: %v", err)
	}
}

func TestRunJSONLCommandReportsPID(t *testing.T) {
	var pids []int
	_, err := runJSONLCommand(context.Background(), "echo", []string{"{}"}, t.TempDir(), nil,
		func(string) {}, func(pid int) { pids = append(pids, pid) })
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(pids) != 1 || pids[0] <= 0 {
		t.Fatalf("pids = %v, want exactly one positive pid", pids)
	}
}

func TestProcessHelpersRejectInvalidPIDs(t *testing.T) {
	for _, pid := range []int{-1, 0, 1} {
		if err := TerminateGroup(pid, 10*time.Millisecond); err == nil {
			t.Fatalf("TerminateGroup(%d) should refuse", pid)
		}
		if _, err := ProcessStartTime(context.Background(), pid); err == nil {
			t.Fatalf("ProcessStartTime(%d) should refuse", pid)
		}
	}
}
