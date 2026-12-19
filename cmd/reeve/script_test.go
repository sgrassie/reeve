package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/cli"
	"github.com/stuart/reeve/internal/config"
)

func TestExitCodeFor(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{nil, 0},
		{errors.New("boom"), 1},
		{&cli.ExitError{Code: cli.ExitTimeout, Err: errors.New("slow")}, 124},
		{errors.Join(errors.New("x"), &cli.ExitError{Code: cli.ExitRunFailed, Err: errors.New("failed")}), 2},
	} {
		if got := exitCodeFor(tc.err); got != tc.want {
			t.Errorf("exitCodeFor(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}

func TestDaemonURLPrefersEnvironment(t *testing.T) {
	cfg := config.Default()
	cfg.Daemon.Listen = "127.0.0.1:7420"
	if got := daemonURL(cfg); got != "http://127.0.0.1:7420" {
		t.Fatalf("default daemon URL = %q", got)
	}
	t.Setenv("REEVE_DAEMON_URL", "http://127.0.0.1:9999")
	if got := daemonURL(cfg); got != "http://127.0.0.1:9999" {
		t.Fatalf("env daemon URL = %q", got)
	}
}

func TestScriptCommandsFailClearlyWithoutADaemon(t *testing.T) {
	cfg := config.Default()
	cfg.Daemon.DBPath = t.TempDir() + "/reeve.db"
	t.Setenv("REEVE_DAEMON_URL", "http://127.0.0.1:1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	err := cmdScript(cfg, t.TempDir(), []string{"ls"})
	if err == nil || exitCodeFor(err) != 1 {
		t.Fatalf("err = %v", err)
	}
}

func TestScriptUsageErrorsDoNotNeedADaemon(t *testing.T) {
	cfg := config.Default()
	cfg.Daemon.DBPath = t.TempDir() + "/reeve.db"
	t.Setenv("REEVE_DAEMON_URL", "http://127.0.0.1:1")
	err := cmdScript(cfg, t.TempDir(), []string{"wait"})
	if got := exitCodeFor(err); got != cli.ExitUsage {
		t.Fatalf("exit %d (err %v), want usage", got, err)
	}
	err = cmdScript(cfg, t.TempDir(), []string{"ls", "--all"})
	if err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("err = %v", err)
	}
}
