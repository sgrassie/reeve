package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/api"
	"github.com/stuart/reeve/internal/cli"
	"github.com/stuart/reeve/internal/client"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/github"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/notify"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
	"github.com/stuart/reeve/internal/tui"
)

func main() {
	level := slog.LevelInfo
	if os.Getenv("REEVE_LOG") == "debug" {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "reeve: %v\n", err)
		os.Exit(exitCodeFor(err))
	}
}

func run(args []string) error {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		printUsage()
		return nil
	}

	subcmd := "tui"
	var subArgs []string
	if len(args) > 0 {
		subcmd = args[0]
		subArgs = args[1:]
	}

	if subcmd == "schema" {
		return cmdSchema(os.Stdout, subArgs)
	}

	cwd, _ := os.Getwd()
	cfg, err := config.Load(cwd)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	switch subcmd {
	case "tui":
		return cmdTUI(cfg, cwd, subArgs)
	case "connect":
		return cmdConnect(cfg, subArgs)
	case "token":
		return cmdToken(os.Stdout, cfg)
	}
	if cli.Handles(subcmd) {
		return cmdScript(cfg, cwd, args)
	}

	// A daemon (`daemon`, or `web` when none is running) holds the database
	// lock for its whole life. Defer the release before opening the store so
	// the store is closed first.
	ownsDB := false
	if subcmd == "daemon" || subcmd == "web" {
		release, owns, err := store.AcquireDaemonLock(cfg.Daemon.DBPath)
		if err != nil {
			return fmt.Errorf("acquire daemon lock: %w", err)
		}
		defer release()
		ownsDB = owns
	}

	st, err := store.Open(cfg.Daemon.DBPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	ctx := context.Background()
	coord, gitMgr, err := initCoordinator(ctx, cfg, st)
	if err != nil {
		return err
	}

	switch subcmd {
	case "daemon":
		return runDaemon(cfg, coord, cwd, ownsDB)
	case "web":
		return cmdWeb(cfg, coord, cwd, subArgs, ownsDB)
	case "status":
		return cmdStatus(ctx, coord)
	case "recommend":
		return cmdRecommend(ctx, coord, gitMgr, cwd, subArgs)
	case "quota":
		return cmdQuota(ctx, coord, subArgs)
	case "memory":
		return cmdMemory(ctx, coord, gitMgr, cwd, subArgs)
	case "worktree":
		return cmdWorktree(ctx, coord, gitMgr, cwd, subArgs)
	case "attach":
		return cmdAttach(ctx, coord, subArgs)
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", subcmd)
	}
}

func initCoordinator(ctx context.Context, cfg *config.Config, st *store.Store) (*coordinator.Coordinator, *gitwt.Manager, error) {
	qe := quota.NewEngine(st)
	if err := qe.SyncConfigPools(ctx, cfg); err != nil {
		return nil, nil, fmt.Errorf("sync quota pools: %w", err)
	}
	bus := events.NewBus(st)
	gitMgr := gitwt.NewManager(st, cfg.Daemon.WorktreeRoot)
	modelClient := models.NewClient(cfg, qe)
	coord := coordinator.New(cfg, st, gitMgr, bus, qe, modelClient, buildAdapters(cfg))
	return coord, gitMgr, nil
}

func buildAdapters(cfg *config.Config) map[string]adapter.AgentAdapter {
	out := make(map[string]adapter.AgentAdapter)
	if ac, ok := cfg.Agents["claude"]; ok {
		out["claude"] = adapter.NewClaude(ac)
	}
	if ac, ok := cfg.Agents["opencode"]; ok {
		out["opencode"] = adapter.NewOpenCode(ac)
	}
	if ac, ok := cfg.Agents["agy"]; ok {
		out["agy"] = adapter.NewAntigravity(ac)
	}
	if ac, ok := cfg.Agents["codex"]; ok {
		out["codex"] = adapter.NewCodex(ac)
	}
	return out
}

func cmdTUI(cfg *config.Config, cwd string, args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	orch := fs.String("orchestrator", cfg.Daemon.DefaultOrchestrator, "primary orchestrator agent (claude, codex, opencode, agy)")
	model := fs.String("model", "", "optional model override for the orchestrator")
	title := fs.String("title", "", "optional session title")
	daemonURL := fs.String("daemon", "http://"+cfg.Daemon.Listen, "daemon base URL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	token, err := cfg.Daemon.LoadOrCreateAPIToken()
	if err != nil {
		return err
	}
	cl := client.New(*daemonURL).WithToken(token)
	var stopEmbedded func()

	// Probe whether reeved is already running; if not, start an embedded daemon for this TUI.
	probeCtx, probeCancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	_, probeErr := cl.Health(probeCtx)
	probeCancel()

	if probeErr != nil {
		releaseLock, ownsDB, err := store.AcquireDaemonLock(cfg.Daemon.DBPath)
		if err != nil {
			return fmt.Errorf("acquire daemon lock: %w", err)
		}
		if !ownsDB {
			return fmt.Errorf("another Reeve daemon holds %s, but %s did not respond to health check: %w", cfg.Daemon.DBPath, *daemonURL, probeErr)
		}
		st, err := store.Open(cfg.Daemon.DBPath)
		if err != nil {
			releaseLock()
			return fmt.Errorf("open store for embedded daemon: %w", err)
		}
		coord, _, err := initCoordinator(context.Background(), cfg, st)
		if err != nil {
			st.Close()
			releaseLock()
			return err
		}

		ln, err := net.Listen("tcp", cfg.Daemon.Listen)
		if err != nil {
			ln, err = net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				st.Close()
				releaseLock()
				return fmt.Errorf("listen embedded daemon: %w", err)
			}
		}
		recoverIfDBOwner(coord, ownsDB, cfg.Daemon.DBPath)
		addr := ln.Addr().String()
		coord.SetMCPBaseURL("http://" + addr + "/mcp")
		probeLoopCtx, probeLoopCancel := context.WithCancel(context.Background())
		coord.StartQuotaProbeLoop(probeLoopCtx, 60*time.Second)
		coord.StartRetentionLoop(probeLoopCtx)
		coord.WarmModelDiscovery(probeLoopCtx)
		coord.SetNotifier(daemonNotifier(cfg))
		coord.StartAttentionWatcher(probeLoopCtx, 250*time.Millisecond, 30*time.Second)
		coord.SetGitHub(daemonGitHub(cfg))
		coord.StartPRWatcher(probeLoopCtx, cfg.GitHub.PollInterval())
		coord.StartRunLog(probeLoopCtx)
		httpSrv := &http.Server{
			Handler:           newAPIHandler(cfg, coord, cwd, token),
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() {
			_ = httpSrv.Serve(ln)
		}()
		cl = client.New("http://" + addr).WithToken(token)
		var stopOnce sync.Once
		stopEmbedded = func() {
			stopOnce.Do(func() {
				probeLoopCancel()
				shutdownCoordinator(coord)
				shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_ = httpSrv.Shutdown(shutCtx)
				_ = st.Close()
				releaseLock()
			})
		}
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGHUP)
		sigDone := make(chan struct{})
		go func() {
			select {
			case <-sigCh:
				stopEmbedded()
				os.Exit(1)
			case <-sigDone:
			}
		}()
		defer func() {
			signal.Stop(sigCh)
			close(sigDone)
			stopEmbedded()
		}()
	}

	proj, sess, err := cl.CreateSession(context.Background(), cwd, *title, *orch, *model)
	if err != nil {
		return fmt.Errorf("start session in %s: %w", cwd, err)
	}
	return tui.Run(cl, proj, sess, tui.Options{Notify: cfg.TUI.Notify})
}

func newAPIHandler(cfg *config.Config, coord *coordinator.Coordinator, cwd, token string) http.Handler {
	return api.NewServer(coord).
		WithDefaultProjectDir(cwd).
		WithAuthToken(token).
		WithDevCORS(cfg.Daemon.DevCORS)
}

// recoverIfDBOwner runs start-up recovery only when this process holds the
// database lock (store.AcquireDaemonLock). Otherwise another live daemon may
// be running the agents recorded in the database, so recovery is skipped.
func recoverIfDBOwner(coord *coordinator.Coordinator, ownsDB bool, dbPath string) {
	if !ownsDB {
		slog.Warn("another Reeve daemon is using this database; skipped recovery of interrupted runs", "db", dbPath)
		return
	}
	coord.RecoverInterrupted(context.Background())
}

// shutdownCoordinator cancels every live run and waits up to 10 s for them
// to finish.
func shutdownCoordinator(coord *coordinator.Coordinator) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := coord.Shutdown(ctx); err != nil {
		slog.Warn("coordinator shutdown", "error", err)
	}
}

func runDaemon(cfg *config.Config, coord *coordinator.Coordinator, cwd string, ownsDB bool) error {
	token, err := cfg.Daemon.LoadOrCreateAPIToken()
	if err != nil {
		return err
	}
	if !cfg.Daemon.ListenIsLoopback() {
		slog.Warn("daemon is listening on a non-loopback address; the API is reachable from the network (token-protected, plain HTTP)", "listen", cfg.Daemon.Listen)
	}
	if cfg.Daemon.DevCORS {
		slog.Warn("daemon.dev_cors is enabled; cross-origin requests from localhost origins are allowed")
	}
	ln, err := net.Listen("tcp", cfg.Daemon.Listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Daemon.Listen, err)
	}
	coord.SetMCPBaseURL("http://" + ln.Addr().String() + "/mcp")
	recoverIfDBOwner(coord, ownsDB, cfg.Daemon.DBPath)

	httpSrv := &http.Server{
		Handler:           logRequests(newAPIHandler(cfg, coord, cwd, token)),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	coord.StartQuotaProbeLoop(ctx, 60*time.Second)
	coord.StartRetentionLoop(ctx)
	coord.WarmModelDiscovery(ctx)
	coord.SetNotifier(daemonNotifier(cfg))
	coord.StartAttentionWatcher(ctx, 250*time.Millisecond, 30*time.Second)
	coord.SetGitHub(daemonGitHub(cfg))
	coord.StartPRWatcher(ctx, cfg.GitHub.PollInterval())
	coord.StartRunLog(ctx)

	errCh := make(chan error, 1)
	go func() {
		slog.Info("reeved listening", "url", "http://"+ln.Addr().String(), "token_file", cfg.Daemon.TokenPath())
		fmt.Printf("Web UI: http://%s/?token=%s\n", ln.Addr().String(), token)
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		shutdownCoordinator(coord)
		return err
	case <-ctx.Done():
		// Restore default signal handling so a second SIGINT/SIGTERM kills
		// the process instead of waiting for shutdown.
		stop()
		shutdownCoordinator(coord)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	}
}

func cmdWeb(cfg *config.Config, coord *coordinator.Coordinator, cwd string, args []string, ownsDB bool) error {
	fs := flag.NewFlagSet("web", flag.ContinueOnError)
	noOpen := fs.Bool("no-open", false, "do not launch the system browser automatically")
	if err := fs.Parse(args); err != nil {
		return err
	}

	token, err := cfg.Daemon.LoadOrCreateAPIToken()
	if err != nil {
		return err
	}
	baseURL := "http://" + cfg.Daemon.Listen
	loginURL := baseURL + "/?token=" + token
	probeCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	_, err = client.New(baseURL).WithToken(token).Health(probeCtx)
	cancel()

	if err == nil {
		fmt.Printf("Reeve Web UI is already running at %s\n", baseURL)
		if !*noOpen {
			openBrowser(loginURL)
		}
		return nil
	}

	if !*noOpen {
		go func() {
			time.Sleep(350 * time.Millisecond)
			openBrowser(loginURL)
		}()
	}
	return runDaemon(cfg, coord, cwd, ownsDB)
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	default:
		return
	}
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}

func cmdStatus(ctx context.Context, coord *coordinator.Coordinator) error {
	info, err := coord.ListAgents(ctx)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(info, "", "  ")
	fmt.Println(string(b))
	return nil
}

func cmdRecommend(ctx context.Context, coord *coordinator.Coordinator, gitMgr *gitwt.Manager, cwd string, args []string) error {
	prompt := strings.TrimSpace(strings.Join(args, " "))
	if prompt == "" {
		return errors.New("usage: reeve recommend <task>")
	}
	proj, _, err := gitMgr.EnsureProject(ctx, cwd, coord.Config().Daemon.DefaultOrchestrator)
	if err != nil {
		return err
	}
	rec, err := coord.RecommendAgent(ctx, proj.ID, prompt)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

func cmdQuota(ctx context.Context, coord *coordinator.Coordinator, args []string) error {
	if len(args) > 0 && args[0] == "probe" {
		results := coord.ProbeQuotas(ctx)
		b, _ := json.MarshalIndent(results, "", "  ")
		fmt.Println(string(b))
		fmt.Println()
	}
	if len(args) > 0 && args[0] == "calibrate" {
		fs := flag.NewFlagSet("quota calibrate", flag.ContinueOnError)
		win := fs.String("window", "5h", "quota window (5h or 7d)")
		resetsIn := fs.String("resets-in", "", "duration until reset, e.g. 3h15m")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 1 || *resetsIn == "" {
			return errors.New("usage: reeve quota calibrate --window 5h --resets-in 3h15m <pool-id>")
		}
		poolID := fs.Arg(0)
		pool, ok := coord.Config().Pools[poolID]
		if !ok {
			return fmt.Errorf("unknown quota pool %q", poolID)
		}
		if *win != "5h" && *win != "7d" {
			return fmt.Errorf("invalid window %q (must be 5h or 7d)", *win)
		}
		if pool.PlanType == config.PlanSubShared {
			return fmt.Errorf("pool %q uses %s and does not support consumer 5h/7d reset timers", poolID, config.PlanSubShared)
		}
		d, err := time.ParseDuration(*resetsIn)
		if err != nil {
			return err
		}
		if d <= 0 {
			return fmt.Errorf("--resets-in must be positive, got %s", d)
		}
		resetsAt := time.Now().UTC().Add(d)
		if err := coord.Quota().CalibrateReset(ctx, poolID, *win, resetsAt, nil, quota.SourceManual); err != nil {
			return err
		}
		fmt.Printf("Calibrated %s (%s) reset to %s\n", poolID, *win, resetsAt.Format(time.RFC3339))
		return nil
	}

	summary, err := coord.Quota().Summary(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "POOL\tPLAN\tWINDOW\tTOKENS\tUTIL %\tRESETS IN\tSOURCE")
	for _, ps := range summary {
		for _, win := range []string{"5h", "7d", "shared", "local", "24h"} {
			ws, ok := ps.Windows[win]
			if !ok {
				continue
			}
			utilStr := "-"
			if ws.UtilizationPct != nil {
				utilStr = fmt.Sprintf("%.1f%%", *ws.UtilizationPct)
			}
			resetStr := "-"
			if ws.ResetsInSec != nil {
				resetStr = (time.Duration(*ws.ResetsInSec) * time.Second).Round(time.Minute).String()
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\t%s\n",
				ps.Pool.ID, ps.Pool.PlanType, ws.WindowKind, ws.Usage.TotalTokens, utilStr, resetStr, ws.Source)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if !slices.ContainsFunc(summary, func(ps quota.PoolStatus) bool { return ps.Pool.PlanType == config.PlanLocal }) {
		return nil
	}
	offload, err := coord.Quota().OffloadWindows(ctx)
	if err != nil {
		return err
	}
	fmt.Println()
	fmt.Println(quota.FormatOffloadLine(offload["24h"], offload["7d"]))
	return nil
}

func cmdMemory(ctx context.Context, coord *coordinator.Coordinator, gitMgr *gitwt.Manager, cwd string, args []string) error {
	proj, _, err := gitMgr.EnsureProject(ctx, cwd, coord.Config().Daemon.DefaultOrchestrator)
	if err != nil {
		return err
	}
	sub := "list"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "list":
		entries, err := coord.Store().ListMemory(ctx, proj.ID, "", "", "", 50)
		if err != nil {
			return err
		}
		for _, e := range entries {
			fmt.Printf("[%s] (%s/%s by %s) %s: %s\n", e.ID, e.Status, e.Kind, e.AuthorAgent, e.TopicKey, e.Content)
		}
		return nil
	case "search":
		if len(args) < 2 {
			return errors.New("usage: reeve memory search <query>")
		}
		entries, err := coord.Store().SearchMemory(ctx, proj.ID, strings.Join(args[1:], " "), "", "", 20)
		if err != nil {
			return err
		}
		for _, e := range entries {
			fmt.Printf("[%s] (%s/%s) %s: %s\n", e.ID, e.Status, e.Kind, e.TopicKey, e.Content)
		}
		return nil
	case "put":
		if len(args) < 4 {
			return errors.New("usage: reeve memory put <topic_key> <kind> <content...>")
		}
		e, err := coord.Store().PutMemory(ctx, &store.MemoryEntry{
			ProjectID:   proj.ID,
			TopicKey:    args[1],
			Kind:        args[2],
			Status:      store.MemoryStatusCanonical,
			Content:     strings.Join(args[3:], " "),
			AuthorAgent: "user",
		})
		if err != nil {
			return err
		}
		fmt.Printf("Saved canonical memory %s (%s)\n", e.ID, e.TopicKey)
		return nil
	case "promote":
		if len(args) < 2 {
			return errors.New("usage: reeve memory promote <id> [canonical|archived]")
		}
		status := store.MemoryStatusCanonical
		if len(args) >= 3 {
			status = args[2]
		}
		e, err := coord.Store().PromoteMemory(ctx, args[1], status)
		if err != nil {
			return err
		}
		fmt.Printf("Updated memory %s -> %s\n", e.ID, e.Status)
		return nil
	default:
		return fmt.Errorf("unknown memory subcommand %q", sub)
	}
}

func cmdWorktree(ctx context.Context, coord *coordinator.Coordinator, gitMgr *gitwt.Manager, cwd string, args []string) error {
	proj, _, err := gitMgr.EnsureProject(ctx, cwd, coord.Config().Daemon.DefaultOrchestrator)
	if err != nil {
		return err
	}
	sub := "list"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "list":
		list, err := coord.ListWorkspaces(ctx, proj.ID)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tBRANCH\tSTATUS\tLOCK\tPATH")
		for _, ws := range list {
			lock := "-"
			if ws.LockRunID != "" {
				lock = ws.LockRunID
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", ws.Name, ws.Branch, ws.Status, lock, ws.Path)
		}
		return tw.Flush()
	case "diff":
		if len(args) < 2 {
			return errors.New("usage: reeve worktree diff <workspace_name>")
		}
		stat, patch, err := coord.DiffWorkspace(ctx, proj.ID, args[1], "base")
		if err != nil {
			return err
		}
		if stat != "" {
			fmt.Println(stat)
			fmt.Println()
		}
		fmt.Print(patch)
		return nil
	case "checkpoint", "checkpoints", "compare":
		if sub == "checkpoint" {
			if len(args) < 2 {
				return errors.New("usage: reeve worktree checkpoint <workspace_name> [summary...]")
			}
			ws, err := coord.Store().GetWorkspaceByName(ctx, proj.ID, args[1])
			if err != nil {
				return err
			}
			summary := strings.Join(args[2:], " ")
			release, standalone, err := store.AcquireDaemonLock(coord.Config().Daemon.DBPath)
			if err != nil {
				return err
			}
			defer release()
			var cp *store.Checkpoint
			if standalone {
				cp, err = coord.CreateManualCheckpoint(ctx, ws, summary)
			} else {
				token, tokenErr := coord.Config().Daemon.ReadAPIToken()
				if tokenErr != nil {
					return tokenErr
				}
				cl := client.New("http://" + coord.Config().Daemon.Listen).WithToken(token)
				cp, err = cl.CreateCheckpoint(ctx, ws.ID, summary)
			}
			if err != nil {
				return err
			}
			if cp == nil {
				return errors.New("daemon returned no checkpoint")
			}
			fmt.Printf("Created checkpoint %s (%s)\n", cp.ID, cp.Summary)
			return nil
		}
		if (sub == "checkpoints" && len(args) != 2) || (sub == "compare" && (len(args) < 3 || len(args) > 4)) {
			if sub == "checkpoints" {
				return errors.New("usage: reeve worktree checkpoints <workspace_name>")
			}
			return errors.New("usage: reeve worktree compare <workspace_name> <from_id> [to_id]")
		}
		ws, err := coord.Store().GetWorkspaceByName(ctx, proj.ID, args[1])
		if err != nil {
			return err
		}
		if sub == "checkpoints" {
			checkpoints, err := coord.Store().ListCheckpoints(ctx, ws.ID)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tCREATED\tRUN\tSUMMARY")
			for _, cp := range checkpoints {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", cp.ID, cp.CreatedAt.Format(time.RFC3339), cp.RunID, cp.Summary)
			}
			return tw.Flush()
		}
		to := ""
		if len(args) == 4 {
			to = args[3]
		}
		stat, patch, err := coord.CompareCheckpoints(ctx, ws, args[2], to)
		if err != nil {
			return err
		}
		if stat != "" {
			fmt.Println(stat)
			fmt.Println()
		}
		fmt.Print(patch)
		return nil
	case "shell":
		if len(args) != 2 {
			return errors.New("usage: reeve worktree shell <workspace_name>")
		}
		ws, err := coord.Store().GetWorkspaceByName(ctx, proj.ID, args[1])
		if err != nil {
			return err
		}
		return cmdWorktreeShell(ctx, coord, ws)
	case "approve-merge":
		if len(args) < 2 {
			return errors.New("usage: reeve worktree approve-merge <merge_id>")
		}
		sha, err := coord.ApproveMerge(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Printf("Approved merge %s -> commit %s\n", args[1], sha)
		return nil
	default:
		return fmt.Errorf("unknown worktree subcommand %q", sub)
	}
}

func printUsage() {
	fmt.Println(`reeve — multi-agent orchestration harness

Usage:
  reeve [tui] [flags]                       Launch interactive Bubble Tea TUI (auto-starts daemon if needed)
  reeve web [--no-open]                     Serve and open the embedded Vue 3 Web UI
  reeve daemon                              Start reeved (Web UI, HTTP/SSE, and scoped MCP server)
  reeve connect <ssh-target> [--web]        Drive a remote reeved through an SSH tunnel (see README)
  reeve token                               Print this host's daemon API token (used by connect)
  reeve status                              Show agent health, models, and quota pools
  reeve schema [--ts]                       Print the daemon API's OpenAPI document (or TypeScript types)
  reeve recommend <task>                    Suggest agents and models for a task
  reeve quota [probe|calibrate ...]         View, probe, or calibrate subscription quota reset timers
  reeve memory [list|search|put|promote]    Manage shared project memory
  reeve attach <session_id|run_id>          Resume an orchestrator session or worker run in its
                                             CLI's interactive mode (worker worktrees are locked
                                             and checkpointed on exit)
  reeve worktree [list|diff|shell|checkpoint|checkpoints|compare|approve-merge]
                                             Inspect and merge agent git worktrees
  reeve worktree shell <workspace_name>     Open $SHELL in a worktree under its write lock;
                                             changes are checkpointed when you exit
  reeve worktree checkpoint <workspace_name> [summary...]
  reeve worktree checkpoints <workspace_name>
  reeve worktree compare <workspace_name> <from_id> [to_id]

Scriptable commands (need a running reeved; all accept --json):
  reeve ls [--all]                          Sessions, active runs, locked worktrees and pending merges
  reeve session resolve|reopen <session_id> Mark a session resolved, or reopen it
  reeve session snooze <session_id> <2h|time> | unsnooze <session_id>
                                             Hide a session from attention until a time
  reeve pause | reeve resume                 Pause this project (cancel its runs, refuse new ones), or resume it
  reeve fork <session_id> [--from <checkpoint_id>] [--title <title>]
                                             Start a side quest, or fork from a checkpoint into a new worktree
  reeve instructions show|edit|history      Show, edit ($EDITOR, or --file <path>|-) or list versions of
                                             this project's instructions, which every agent brief includes
  reeve chat [--orchestrator <agent>] [--model <model-id>] [--wait] ["<message>"]
                                             Talk to the project chat, the coordinator above this project's
                                             sessions; without a message, show recent session updates
  reeve pr on|off|ls|watch|unwatch           Watch pull requests: wake a session on failing checks
                                             and reviews (uses gh on this machine; per project)
  reeve outputs [ls|get|put|rm]              List, download, add or remove this project's outputs
                                             (reports and other files agents save with files_put)
  reeve decide <decision_id> <option>        Answer a question an agent asked (options from 1)
  reeve events [--session <id>] [--run <id>]
                                             Stream live events until interrupted
  reeve prompt --session <id> [--wait] [--timeout 5m] "<message>"
                                             Send a prompt; print the run ID, or with --wait its output
  reeve run read <run_id> [--events]        Print a run's final output or its events
  reeve wait <run_id> [--timeout 5m]        Block until a run finishes
  reeve template list                       List workflow templates ([templates.<name>] in config)
  reeve template run <name> --session <id> [--worktree <name>] [--wait] [extra instructions...]
                                             Ask the orchestrator to run a template

  REEVE_DAEMON_URL and REEVE_DAEMON_TOKEN override the daemon address and token.
  Exit codes: 0 success, 1 error, 2 run failed, 3 run cancelled, 64 usage, 124 timeout.`)
}

// statusRecorder captures the response status for request logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Flush keeps SSE streaming working through the logging wrapper.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// logRequests logs each API request at debug level and failures at warn level.
// MCP paths are logged without the run token.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		p := r.URL.Path
		if strings.HasPrefix(p, "/mcp/") {
			p = "/mcp/<token>"
		}
		level := slog.LevelDebug
		if rec.status >= 400 {
			level = slog.LevelWarn
		}
		slog.Log(r.Context(), level, "http request", "method", r.Method, "path", p, "status", rec.status, "duration", time.Since(start))
	})
}

// daemonNotifier builds the notifiers [notify] in the global config turns on.
// daemonGitHub reads pull requests with the gh named in the global config.
// It only polls projects that opted in to watching.
func daemonGitHub(cfg *config.Config) *github.GHClient {
	path := cfg.GitHub.GH
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, rest)
		}
	}
	return &github.GHClient{Path: path}
}

func daemonNotifier(cfg *config.Config) notify.Notifier {
	home, _ := os.UserHomeDir()
	return notify.FromConfig(cfg.Notify, runtime.GOOS, home)
}
