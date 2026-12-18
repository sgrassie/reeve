package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stuart/reeve/internal/config"
)

type server struct {
	pid        int
	id         string
	dir        string
	executable string
	image      string
	subcommand string
	transient  bool
}

func standalone(arg string) bool {
	return arg == "daemon" || arg == "web"
}

func findServer(target, scope, checkout string) (*server, error) {
	pids, err := processes(target)
	if err != nil {
		return nil, fmt.Errorf("find standalone servers: %w", err)
	}
	var matching, alternatives []*server
	var currentListen string
	if scope == "default" {
		if cfg, err := config.Load("."); err == nil {
			currentListen = cfg.Daemon.Listen
		}
	}
	for _, pid := range pids {
		candidate, err := inspect(pid)
		if err != nil || candidate == nil {
			continue // Processes may exit while the snapshot is being inspected.
		}
		if scope == "target" && candidate.executable != target {
			continue
		}
		if !isReeve(candidate.image) {
			continue
		}
		if candidate.executable == target {
			matching = append(matching, candidate)
			continue
		}
		cfg, err := config.Load(candidate.dir)
		checkoutBinary := candidate.executable == filepath.Join(checkout, "reeve")
		if !checkoutBinary && (currentListen == "" || err != nil || cfg.Daemon.Listen != currentListen) {
			continue
		}
		ports, err := listenerPorts(pid)
		if err != nil || len(ports) == 0 {
			continue
		}
		candidate.transient = strings.HasPrefix(filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(candidate.executable)))), "go-build")
		alternatives = append(alternatives, candidate)
	}
	if len(matching) == 0 {
		matching = alternatives
	}
	switch len(matching) {
	case 0:
		return nil, nil
	case 1:
		return matching[0], nil
	default:
		return nil, errors.New("multiple standalone servers match the installation; use --no-restart or target one with --bin-dir")
	}
}

func (s *server) baseURL(pid int, listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	ports, err := listenerPorts(pid)
	if err != nil {
		return "", err
	}
	if port == "0" && len(ports) == 1 {
		port = ports[0]
	}
	// Resolve port aliases and normalise leading zeros like net.Listen does.
	if n, err := net.LookupPort("tcp", port); err == nil {
		port = strconv.Itoa(n)
	}
	if !slices.Contains(ports, port) {
		return "", fmt.Errorf("PID %d is not listening on %s", pid, listen)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

var localHTTP = &http.Client{
	Transport: &http.Transport{},
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// get fetches endpoint as JSON, authenticating with the daemon API token for
// cfg. The token is read on every call because a freshly launched daemon
// creates it at start-up.
func get(ctx context.Context, cfg *config.Config, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if token, err := cfg.Daemon.ReadAPIToken(); err == nil && token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := localHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned %s", endpoint, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(out)
}

func (s *server) checkIdle() error {
	cfg, err := config.Load(s.dir)
	if err != nil {
		return err
	}
	endpoint, err := s.baseURL(s.pid, cfg.Daemon.Listen)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var bootstrap struct {
		DefaultDir string `json:"default_project_dir"`
	}
	if err := get(ctx, cfg, endpoint+"/api/v1/bootstrap", &bootstrap); err != nil {
		return err
	}
	dir, _ := filepath.EvalSymlinks(bootstrap.DefaultDir)
	if dir != s.dir && bootstrap.DefaultDir != s.dir {
		return errors.New("server does not report its expected working directory")
	}

	type entry struct{ ID string }
	var projects struct{ Projects []entry }
	if err := get(ctx, cfg, endpoint+"/api/v1/projects", &projects); err != nil {
		return err
	}
	for _, project := range projects.Projects {
		var sessions struct{ Sessions []entry }
		if err := get(ctx, cfg, endpoint+"/api/v1/sessions?project_id="+url.QueryEscape(project.ID), &sessions); err != nil {
			return err
		}
		for _, session := range sessions.Sessions {
			var details struct {
				Runs []struct{ ID, Status string }
			}
			if err := get(ctx, cfg, endpoint+"/api/v1/sessions/"+url.PathEscape(session.ID), &details); err != nil {
				return err
			}
			for _, run := range details.Runs {
				if run.Status == "running" || run.Status == "queued" {
					return fmt.Errorf("run %s is %s; finish active runs before upgrading", run.ID, run.Status)
				}
			}
		}
	}
	return nil
}

func (s *server) stop() error {
	process, err := os.FindProcess(s.pid)
	if err != nil {
		return err
	}
	defer process.Release()
	id, err := processID(s.pid)
	if err != nil || id != s.id {
		return fmt.Errorf("server PID %d changed before restart; rerun the installer", s.pid)
	}
	if err := process.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop server PID %d: %w", s.pid, err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		id, err := processID(s.pid)
		if errors.Is(err, os.ErrNotExist) || (err == nil && id != s.id) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("confirm server PID %d stopped: %w", s.pid, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("server PID %d did not stop within 8 seconds", s.pid)
}

func (s *server) launch(executable string) error {
	cfg, err := config.Load(s.dir)
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	logDir := filepath.Join(home, ".local", "share", "reeve", "logs")
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return fmt.Errorf("create server log directory: %w", err)
	}
	log, err := os.CreateTemp(logDir, "server-*.log")
	if err != nil {
		return fmt.Errorf("open server log: %w", err)
	}
	defer log.Close()

	args := []string{s.subcommand}
	if s.subcommand == "web" {
		args = append(args, "--no-open")
	}
	cmd := exec.Command(executable, args...)
	cmd.Dir = s.dir
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	var lastErr error
	for {
		select {
		case err := <-done:
			if err == nil {
				err = errors.New("server exited")
			}
			return fmt.Errorf("PID %d stopped before passing health check: %w (log %s)", cmd.Process.Pid, err, log.Name())
		case <-ctx.Done():
			if cmd.Process != nil && cmd.Process.Pid > 1 {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
			<-done
			return fmt.Errorf("PID %d did not pass health check: %v (log %s)", cmd.Process.Pid, lastErr, log.Name())
		case <-tick.C:
			endpoint, err := s.baseURL(cmd.Process.Pid, cfg.Daemon.Listen)
			if err != nil {
				lastErr = err
				continue
			}
			var health struct{ Status string }
			probe, cancelProbe := context.WithTimeout(ctx, time.Second)
			err = get(probe, cfg, endpoint+"/api/v1/health", &health)
			cancelProbe()
			if err != nil {
				lastErr = err
				continue
			}
			if health.Status != "ok" {
				lastErr = fmt.Errorf("reported health status %q", health.Status)
				continue
			}
			fmt.Printf("Reeve server running at %s (PID %d, log %s)\n", endpoint, cmd.Process.Pid, log.Name())
			return nil
		}
	}
}
