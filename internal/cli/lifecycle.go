package cli

import (
	"context"
	"flag"
	"fmt"
	"time"
)

// snooze snoozes a session until a time (a duration from now or an RFC 3339
// time), or ends its snooze.
func (a *App) snooze(ctx context.Context, on bool, args []string) error {
	fs := flag.NewFlagSet("session snooze", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print the session as JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	var until *time.Time
	switch {
	case on && len(positional) == 2:
		t, err := parseUntil(positional[1], time.Now())
		if err != nil {
			return usageError("%v; %s", err, sessionUsage)
		}
		until = &t
	case !on && len(positional) == 1:
	default:
		return usageError(sessionUsage)
	}
	sess, err := a.Daemon.SnoozeSession(ctx, positional[0], until)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.Out, sess)
	}
	if sess.SnoozedUntil == nil {
		_, err = fmt.Fprintf(a.Out, "unsnoozed %s\n", sess.ID)
		return err
	}
	_, err = fmt.Fprintf(a.Out, "snoozed %s until %s\n", sess.ID, sess.SnoozedUntil.Local().Format("Mon 2 Jan 15:04"))
	return err
}

// parseUntil reads a duration from now, such as 90m or 2h, or an RFC 3339 time.
func parseUntil(s string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%q is not a duration such as 2h or an RFC 3339 time", s)
}

// pause pauses or resumes the current project.
func (a *App) pause(ctx context.Context, paused bool, args []string) error {
	if len(args) != 0 {
		return usageError("usage: reeve pause | reeve resume")
	}
	proj, err := a.currentProject(ctx)
	if err != nil {
		return err
	}
	updated, err := a.Daemon.PauseProject(ctx, proj.ID, paused)
	if err != nil {
		return err
	}
	if updated.Paused {
		_, err = fmt.Fprintf(a.Out, "paused %s: its runs were cancelled and new ones are refused until you run reeve resume\n", updated.Name)
	} else {
		_, err = fmt.Fprintf(a.Out, "resumed %s\n", updated.Name)
	}
	return err
}
