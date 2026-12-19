package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/stuart/reeve/internal/client"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/tui"
	"github.com/stuart/reeve/internal/tunnel"
)

// cmdToken prints this host's daemon API token, for `reeve connect` on
// another machine to read over ssh.
func cmdToken(w io.Writer, cfg *config.Config) error {
	tok, err := cfg.Daemon.ReadAPIToken()
	if err != nil {
		return err
	}
	if tok == "" {
		return errors.New("no daemon token yet: start `reeve daemon` on this host first")
	}
	_, err = fmt.Fprintln(w, tok)
	return err
}

type connectArgs struct {
	opts    tunnel.Options
	web     bool
	noOpen  bool
	project string
}

// sshOptions collects repeated --ssh-option values as ssh -o arguments.
type sshOptions []string

func (s *sshOptions) String() string { return strings.Join(*s, " ") }
func (s *sshOptions) Set(v string) error {
	*s = append(*s, "-o", v)
	return nil
}

const connectUsage = "usage: reeve connect <ssh-target> [--remote-port 7420] [--local-port 0] [--web [--no-open]] [--project <remote-dir>] [--remote-reeve reeve] [--ssh-option key=value ...]"

// parseConnectArgs accepts flags before or after the target.
func parseConnectArgs(args []string) (connectArgs, error) {
	var c connectArgs
	var sshOpts sshOptions
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.IntVar(&c.opts.RemotePort, "remote-port", 7420, "port reeved listens on at the remote 127.0.0.1")
	fs.IntVar(&c.opts.LocalPort, "local-port", 0, "local port to forward from (0 picks a free one)")
	fs.StringVar(&c.opts.RemoteReeve, "remote-reeve", "reeve", "reeve command on the remote host")
	fs.StringVar(&c.project, "project", "", "remote project directory for the TUI session")
	fs.BoolVar(&c.web, "web", false, "open the remote Web UI instead of the TUI")
	fs.BoolVar(&c.noOpen, "no-open", false, "with --web, print the URL without opening a browser")
	fs.Var(&sshOpts, "ssh-option", "extra ssh -o option (repeatable)")

	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return c, fmt.Errorf("%w\n%s", err, connectUsage)
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(positional) != 1 {
		return c, errors.New(connectUsage)
	}
	c.opts.Target = positional[0]
	if c.opts.RemotePort < 1 || c.opts.RemotePort > 65535 {
		return c, fmt.Errorf("--remote-port %d is out of range (1-65535)\n%s", c.opts.RemotePort, connectUsage)
	}
	if c.opts.LocalPort < 0 || c.opts.LocalPort > 65535 {
		return c, fmt.Errorf("--local-port %d is out of range (0-65535)\n%s", c.opts.LocalPort, connectUsage)
	}
	if len(sshOpts) > 0 {
		c.opts.SSHArgs = []string(sshOpts)
	}
	return c, nil
}

// webLoginURL signs the browser in to the daemon at baseURL.
func webLoginURL(baseURL, token string) string {
	return baseURL + "/?token=" + url.QueryEscape(token)
}

// remoteProjectDir picks the remote directory for a TUI session: the flag,
// else the remote daemon's last active project, else its default directory.
func remoteProjectDir(ctx context.Context, cl *client.Client, flagDir string) (string, error) {
	if flagDir != "" {
		return flagDir, nil
	}
	boot, err := cl.Bootstrap(ctx)
	if err != nil {
		return "", err
	}
	if boot.LastActiveProjectID != "" {
		projects, err := cl.ListProjects(ctx)
		if err != nil {
			return "", err
		}
		for _, p := range projects {
			if p.ID == boot.LastActiveProjectID {
				return p.RootPath, nil
			}
		}
	}
	if boot.DefaultProjectDir == "" {
		return "", errors.New("the remote daemon has no default project: pass --project <remote-dir>")
	}
	return boot.DefaultProjectDir, nil
}

// cmdConnect tunnels to a remote reeved over ssh and drives it from the
// local TUI, or the browser with --web. The tunnel is closed on exit and on
// SIGINT, SIGTERM and SIGHUP.
func cmdConnect(cfg *config.Config, args []string) error {
	c, err := parseConnectArgs(args)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	fmt.Fprintf(os.Stderr, "reeve: connecting to %s over ssh…\n", c.opts.Target)
	tun, err := tunnel.Open(ctx, c.opts)
	if err != nil {
		return err
	}
	defer tun.Close()

	if c.web {
		login := webLoginURL(tun.URL, tun.Token)
		fmt.Printf("Remote Reeve Web UI on %s: %s\n", c.opts.Target, login)
		fmt.Println("Press Ctrl-C to close the tunnel.")
		if !c.noOpen {
			openBrowser(login)
		}
		select {
		case <-ctx.Done():
		case <-tun.Done():
			return fmt.Errorf("the ssh tunnel to %s closed", c.opts.Target)
		}
		return nil
	}

	cl := client.New(tun.URL).WithToken(tun.Token)
	dir, err := remoteProjectDir(ctx, cl, c.project)
	if err != nil {
		return err
	}
	proj, sess, err := cl.CreateSession(ctx, dir, "", "", "")
	if err != nil {
		return fmt.Errorf("start a session in %s on %s: %w", dir, c.opts.Target, err)
	}
	// A SIGTERM or SIGHUP cancels ctx: the TUI restores the terminal and
	// returns, then the deferred Close ends the tunnel.
	if err := tui.RunContext(ctx, cl, proj, sess, tui.Options{Notify: cfg.TUI.Notify}); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("disconnected from %s: interrupted", c.opts.Target)
		}
		return err
	}
	return nil
}
