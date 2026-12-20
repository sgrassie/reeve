package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/stuart/reeve/internal/cli"
	"github.com/stuart/reeve/internal/client"
	"github.com/stuart/reeve/internal/config"
)

// daemonURL is the reeved address scriptable commands talk to. The
// REEVE_DAEMON_URL environment variable overrides the configured listen
// address.
func daemonURL(cfg *config.Config) string {
	if u := strings.TrimSpace(os.Getenv("REEVE_DAEMON_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "http://" + cfg.Daemon.Listen
}

// daemonToken is the bearer token for daemonURL: REEVE_DAEMON_TOKEN, else the
// local daemon's token file.
func daemonToken(cfg *config.Config) (string, error) {
	if tok := strings.TrimSpace(os.Getenv("REEVE_DAEMON_TOKEN")); tok != "" {
		return tok, nil
	}
	return cfg.Daemon.ReadAPIToken()
}

// cmdScript runs a scriptable command (ls, events, prompt, run read, wait)
// against a running reeved. Unlike the TUI it never starts a daemon.
func cmdScript(cfg *config.Config, cwd string, args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	token, err := daemonToken(cfg)
	if err != nil {
		return fmt.Errorf("read daemon token: %w", err)
	}
	base := daemonURL(cfg)
	cl := client.New(base).WithToken(token)
	app := &cli.App{Daemon: cl, Out: os.Stdout, Cwd: cwd, In: os.Stdin, Editor: cli.TerminalEditor}
	// Usage errors are reported before any request, so only a failed
	// connection needs explaining here.
	err = app.Run(ctx, args)
	var netErr *url.Error
	if errors.As(err, &netErr) && ctx.Err() == nil {
		return fmt.Errorf("reeved is not reachable at %s (start it with `reeve daemon`): %w", base, err)
	}
	return err
}

// exitCodeFor maps a command error to the process exit code.
func exitCodeFor(err error) int {
	if err == nil {
		return 0
	}
	var exit *cli.ExitError
	if errors.As(err, &exit) {
		return exit.Code
	}
	return 1
}
