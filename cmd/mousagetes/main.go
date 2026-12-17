package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/stuart/mousagetes/internal/adapter"
	"github.com/stuart/mousagetes/internal/api"
	"github.com/stuart/mousagetes/internal/config"
	"github.com/stuart/mousagetes/internal/coordinator"
	"github.com/stuart/mousagetes/internal/events"
	"github.com/stuart/mousagetes/internal/gitwt"
	"github.com/stuart/mousagetes/internal/models"
	"github.com/stuart/mousagetes/internal/quota"
	"github.com/stuart/mousagetes/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "mousagetes: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		printUsage()
		return nil
	}

	cwd, _ := os.Getwd()
	cfg, err := config.Load(cwd)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	st, err := store.Open(cfg.Daemon.DBPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	ctx := context.Background()
	qe := quota.NewEngine(st)
	if err := qe.SyncConfigPools(ctx, cfg); err != nil {
		return fmt.Errorf("sync quota pools: %w", err)
	}
	bus := events.NewBus(st)
	gitMgr := gitwt.NewManager(st, cfg.Daemon.WorktreeRoot)
	modelClient := models.NewClient(cfg, qe)

	adapters := buildAdapters(cfg)
	coord := coordinator.New(cfg, st, gitMgr, bus, qe, modelClient, adapters)

	switch args[0] {
	case "daemon":
		return runDaemon(cfg, coord)
	case "status":
		return cmdStatus(ctx, coord)
	case "quota":
		return cmdQuota(ctx, coord, args[1:])
	case "memory":
		return cmdMemory(ctx, coord, gitMgr, cwd, args[1:])
	case "worktree":
		return cmdWorktree(ctx, coord, gitMgr, cwd, args[1:])
	case "help", "-h", "--help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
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

func runDaemon(cfg *config.Config, coord *coordinator.Coordinator) error {
	httpSrv := &http.Server{
		Addr:              cfg.Daemon.Listen,
		Handler:           api.NewServer(coord),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("mousagetesd listening on http://%s (MCP at /mcp/<token>)\n", cfg.Daemon.Listen)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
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

func cmdQuota(ctx context.Context, coord *coordinator.Coordinator, args []string) error {
	if len(args) > 0 && args[0] == "calibrate" {
		fs := flag.NewFlagSet("quota calibrate", flag.ContinueOnError)
		win := fs.String("window", "5h", "quota window (5h or 7d)")
		resetsIn := fs.String("resets-in", "", "duration until reset, e.g. 3h15m")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() < 1 || *resetsIn == "" {
			return errors.New("usage: mousagetes quota calibrate --window 5h --resets-in 3h15m <pool-id>")
		}
		poolID := fs.Arg(0)
		d, err := time.ParseDuration(*resetsIn)
		if err != nil {
			return err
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
	fmt.Fprintln(tw, "POOL\tPLAN\tWINDOW\tTOKENS\tRESETS IN\tSOURCE")
	for _, ps := range summary {
		for _, win := range []string{"5h", "7d", "shared", "local", "24h"} {
			ws, ok := ps.Windows[win]
			if !ok {
				continue
			}
			resetStr := "-"
			if ws.ResetsInSec != nil {
				resetStr = (time.Duration(*ws.ResetsInSec) * time.Second).Round(time.Minute).String()
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n",
				ps.Pool.ID, ps.Pool.PlanType, ws.WindowKind, ws.Usage.TotalTokens, resetStr, ws.Source)
		}
	}
	return tw.Flush()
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
			return errors.New("usage: mousagetes memory search <query>")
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
			return errors.New("usage: mousagetes memory put <topic_key> <kind> <content...>")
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
			return errors.New("usage: mousagetes memory promote <id> [canonical|archived]")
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
			return errors.New("usage: mousagetes worktree diff <workspace_name>")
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
	case "approve-merge":
		if len(args) < 2 {
			return errors.New("usage: mousagetes worktree approve-merge <merge_id>")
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
	fmt.Println(`mousagetes — multi-agent orchestration harness

Usage:
  mousagetes daemon                              Start mousagetesd (HTTP/SSE + scoped MCP server)
  mousagetes status                              Show agent health, models, and quota pools
  mousagetes quota [calibrate ...]               View or calibrate subscription quota reset timers
  mousagetes memory [list|search|put|promote]    Manage shared project memory
  mousagetes worktree [list|diff|approve-merge]  Inspect and merge agent git worktrees`)
}
