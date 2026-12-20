package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/stuart/reeve/internal/store"
)

const prUsage = "usage: reeve pr on|off | watch <session_id> <pr_url|owner/repo#n> | unwatch <watch_id> | ls [--all] [--json]"

// pr manages the pull request watcher for the current project.
func (a *App) pr(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usageError(prUsage)
	}
	switch args[0] {
	case "on", "off":
		if len(args) != 1 {
			return usageError(prUsage)
		}
		proj, err := a.currentProject(ctx)
		if err != nil {
			return err
		}
		updated, err := a.Daemon.SetPRWatching(ctx, proj.ID, args[0] == "on")
		if err != nil {
			return err
		}
		state := "off"
		if updated.WatchPRs {
			state = "on"
		}
		_, err = fmt.Fprintf(a.Out, "pull request watching is %s for %s\n", state, updated.Name)
		return err
	case "watch":
		if len(args) != 3 {
			return usageError(prUsage)
		}
		w, err := a.Daemon.WatchPR(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(a.Out, "watching %s/%s#%d for %s (%s)\n", w.Owner, w.Repo, w.Number, w.SessionID, w.ID)
		return err
	case "unwatch":
		if len(args) != 2 {
			return usageError(prUsage)
		}
		w, err := a.Daemon.UnwatchPR(ctx, args[1])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(a.Out, "stopped watching %s/%s#%d\n", w.Owner, w.Repo, w.Number)
		return err
	case "ls":
		return a.prList(ctx, args[1:])
	default:
		return usageError(prUsage)
	}
}

func (a *App) prList(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pr ls", flag.ContinueOnError)
	all := fs.Bool("all", false, "include stopped watches")
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return usageError(prUsage)
	}
	proj, err := a.currentProject(ctx)
	if err != nil {
		return err
	}
	watches, err := a.Daemon.ListPRWatches(ctx, proj.ID, !*all)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.Out, nonNilSlice(watches))
	}
	if len(watches) == 0 {
		state := "off; turn it on with: reeve pr on"
		if proj.WatchPRs {
			state = "on"
		}
		_, err = fmt.Fprintf(a.Out, "No pull requests watched (watching is %s).\n", state)
		return err
	}
	for _, w := range watches {
		if _, err := fmt.Fprintf(a.Out, "%s  %s/%s#%d  %s  %s\n", w.ID, w.Owner, w.Repo, w.Number, w.SessionID, prWatchState(w)); err != nil {
			return err
		}
	}
	return nil
}

func prWatchState(w *store.PRWatch) string {
	switch {
	case w.LastError != "":
		return "error: " + w.LastError
	case !w.Active:
		return "stopped"
	case w.Ready:
		return "checks passed"
	default:
		return "watching"
	}
}
