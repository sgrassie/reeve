// Package tunnel connects to a reeved on another machine through an SSH
// local port forward. A single ssh process forwards the daemon's loopback
// port and prints the remote daemon's API token (`reeve token`); it then
// stays up for as long as its stdin is open. Closing the tunnel closes
// stdin, so ssh also ends when this process dies, even by SIGKILL, and no
// ssh process is left behind.
package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Options describe a tunnel.
type Options struct {
	// Target is the ssh destination, such as user@host or a Host alias.
	Target string
	// RemotePort is the port reeved listens on at the remote 127.0.0.1.
	RemotePort int
	// LocalPort is the local port to forward from; 0 picks a free one.
	LocalPort int
	// SSH is the ssh binary; empty means "ssh".
	SSH string
	// SSHArgs are extra ssh options, placed before the target.
	SSHArgs []string
	// RemoteReeve is the reeve command on the remote host; empty means "reeve".
	RemoteReeve string
	// ReadyTimeout bounds the wait for the remote daemon once ssh has
	// connected; 0 means 20 s. Authentication itself is not timed, since
	// ssh may be waiting for a passphrase.
	ReadyTimeout time.Duration
	// Stderr receives ssh's diagnostics; nil means os.Stderr.
	Stderr io.Writer
}

// Tunnel is an open forward to a remote daemon.
type Tunnel struct {
	// URL is the local base URL of the remote daemon.
	URL string
	// Token is the remote daemon's API token.
	Token string

	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  chan struct{}
	err   error
	once  sync.Once
}

const (
	defaultRemotePort   = 7420
	defaultReadyTimeout = 20 * time.Second
	// closeGrace is how long Close waits after closing stdin before it
	// sends SIGTERM. ssh exits on stdin EOF only once forwarded connections
	// (the TUI's event stream, a browser tab) have closed; SIGTERM is a
	// clean exit for it too.
	closeGrace = 500 * time.Millisecond
	killGrace  = 3 * time.Second
)

func (o Options) withDefaults() Options {
	if o.RemotePort == 0 {
		o.RemotePort = defaultRemotePort
	}
	if o.SSH == "" {
		o.SSH = "ssh"
	}
	if o.RemoteReeve == "" {
		o.RemoteReeve = "reeve"
	}
	if o.ReadyTimeout == 0 {
		o.ReadyTimeout = defaultReadyTimeout
	}
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	return o
}

// validatePorts rejects ports ssh -L cannot use. LocalPort 0 means "pick
// one"; RemotePort 0 has already become the default.
func (o Options) validatePorts() error {
	if o.RemotePort < 1 || o.RemotePort > 65535 {
		return fmt.Errorf("remote port %d is out of range (1-65535)", o.RemotePort)
	}
	if o.LocalPort < 0 || o.LocalPort > 65535 {
		return fmt.Errorf("local port %d is out of range (0-65535)", o.LocalPort)
	}
	return nil
}

// sshArgs builds the ssh command line for a forward from localPort.
func (o Options) sshArgs(localPort int) []string {
	args := []string{
		"-o", "ExitOnForwardFailure=yes",
		"-o", "ServerAliveInterval=30",
		"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", localPort, o.RemotePort),
	}
	args = append(args, o.SSHArgs...)
	return append(args, o.Target, "--", o.RemoteReeve+" token && exec cat")
}

// FreeLocalPort returns a loopback port that was free a moment ago.
func FreeLocalPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// Open starts ssh, reads the remote token and waits until the remote daemon
// answers through the forward. On any failure ssh is stopped.
func Open(ctx context.Context, o Options) (*Tunnel, error) {
	o = o.withDefaults()
	if o.Target == "" || strings.HasPrefix(o.Target, "-") {
		return nil, fmt.Errorf("invalid ssh target %q", o.Target)
	}
	if err := o.validatePorts(); err != nil {
		return nil, err
	}
	localPort := o.LocalPort
	if localPort == 0 {
		p, err := FreeLocalPort()
		if err != nil {
			return nil, fmt.Errorf("pick a local port: %w", err)
		}
		localPort = p
	}

	cmd := exec.Command(o.SSH, o.sshArgs(localPort)...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderrTail tailBuffer
	cmd.Stderr = io.MultiWriter(o.Stderr, &stderrTail)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", o.SSH, err)
	}
	t := &Tunnel{
		URL:   "http://127.0.0.1:" + strconv.Itoa(localPort),
		cmd:   cmd,
		stdin: stdin,
		done:  make(chan struct{}),
	}

	tokenCh := make(chan string, 1)
	go func() {
		r := bufio.NewReader(stdout)
		line, _ := r.ReadString('\n')
		tokenCh <- strings.TrimSpace(line)
		_, _ = io.Copy(io.Discard, r)
		// Wait closes the stdout pipe, so it may only run once every read
		// has finished (os/exec's StdoutPipe contract). ssh closes stdout
		// when it exits, so the copy above ends then.
		t.err = cmd.Wait()
		close(t.done)
	}()

	exited := func() error {
		msg := strings.TrimSpace(stderrTail.String())
		if msg == "" {
			msg = fmt.Sprint(t.err)
		}
		return fmt.Errorf("ssh to %s ended: %s", o.Target, msg)
	}

	var token string
	select {
	case token = <-tokenCh:
	case <-t.done:
		return nil, exited()
	case <-ctx.Done():
		_ = t.Close()
		return nil, ctx.Err()
	}
	if token == "" {
		_ = t.Close()
		if msg := strings.TrimSpace(stderrTail.String()); msg != "" {
			return nil, fmt.Errorf("no daemon token from %s: %s", o.Target, msg)
		}
		return nil, fmt.Errorf("no daemon token from %s: is reeve installed there, and has `reeve daemon` run?", o.Target)
	}
	t.Token = token

	if err := t.waitReady(ctx, o.ReadyTimeout); err != nil {
		select {
		case <-t.done:
			return nil, exited()
		default:
		}
		_ = t.Close()
		return nil, fmt.Errorf("no reeve daemon answered on %s port %d: %w (start one there with `reeve daemon`)", o.Target, o.RemotePort, err)
	}
	return t, nil
}

func (t *Tunnel) waitReady(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// No keep-alive: an idle forwarded connection would hold ssh open.
	hc := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	var last error
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, t.URL+"/api/v1/health", nil)
		req.Header.Set("Authorization", "Bearer "+t.Token)
		resp, err := hc.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("health returned HTTP %d", resp.StatusCode)
			if resp.StatusCode == http.StatusUnauthorized {
				return err
			}
		}
		last = err
		select {
		case <-t.done:
			return errors.New("ssh exited")
		case <-ctx.Done():
			return last
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Done is closed once ssh has exited.
func (t *Tunnel) Done() <-chan struct{} { return t.done }

// Close ends the tunnel: it closes ssh's stdin, which ends the remote
// command and so ssh once no forwarded connection is open, then sends
// SIGTERM, and SIGKILL as a last resort.
func (t *Tunnel) Close() error {
	var err error
	t.once.Do(func() {
		_ = t.stdin.Close()
		select {
		case <-t.done:
			return
		case <-time.After(closeGrace):
		}
		_ = t.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-t.done:
			return
		case <-time.After(killGrace):
		}
		if kerr := t.cmd.Process.Kill(); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) {
			err = kerr
		}
		<-t.done
	})
	return err
}

// tailBuffer keeps the last few KB written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Write(p)
	if over := b.buf.Len() - 4096; over > 0 {
		b.buf.Next(over)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
