package adapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ProcessStartTime returns the OS-reported start time of pid (`ps -o lstart=`),
// which together with the PID identifies a process across PID reuse. It returns
// an error if the process does not exist or ps fails.
func ProcessStartTime(ctx context.Context, pid int) (string, error) {
	if pid <= 1 {
		return "", fmt.Errorf("refusing to inspect invalid pid %d", pid)
	}
	cmd := exec.CommandContext(ctx, "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("ps start time for pid %d: %w", pid, err)
	}
	s := strings.TrimSpace(string(out))
	if s == "" {
		return "", fmt.Errorf("ps start time for pid %d: no such process", pid)
	}
	return s, nil
}

// TerminateGroup sends SIGTERM to the process group led by pid, then SIGKILL
// once grace has elapsed if any member of the group is still alive. A missing
// process group is not an error.
func TerminateGroup(pid int, grace time.Duration) error {
	if pid <= 1 {
		return fmt.Errorf("refusing to signal invalid pid %d", pid)
	}
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return fmt.Errorf("sigterm process group %d: %w", pid, err)
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if !groupAlive(pid) {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !groupAlive(pid) {
		return nil
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("sigkill process group %d: %w", pid, err)
	}
	return nil
}

// groupAlive reports whether any process remains in the group led by pgid.
func groupAlive(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
