package cli

import (
	"context"
	"flag"
	"fmt"
	"strings"
)

const chatUsage = `usage: reeve chat [--orchestrator <agent>] [--model <model-id>] [--wait] [--timeout 5m] [--json] ["<message>"]`

// chatUpdates is how many recent session updates `reeve chat` prints.
const chatUpdates = 10

// chat talks to the current project's coordinator conversation. Without a
// message it prints the chat's session ID and recent session updates; with
// one it sends it like `reeve prompt`.
func (a *App) chat(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	orchestrator := fs.String("orchestrator", "", "switch the project chat's orchestrator agent (claude, codex, opencode, agy)")
	model := fs.String("model", "", "model ID for the orchestrator; empty uses its CLI default")
	wait := fs.Bool("wait", false, "wait for the coordinator's reply and print it")
	timeout := fs.Duration("timeout", 0, "with --wait, give up after this long (exit 124)")
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if *timeout < 0 {
		return usageError(chatUsage)
	}
	proj, err := a.currentProject(ctx)
	if err != nil {
		return err
	}
	sess, err := a.Daemon.ProjectChat(ctx, proj.ID)
	if err != nil {
		return err
	}
	agent := strings.TrimSpace(*orchestrator)
	modelID := strings.TrimSpace(*model)
	if agent != "" || modelID != "" {
		if agent == "" {
			agent = sess.OrchestratorAgent
		}
		sess, err = a.Daemon.SwitchOrchestrator(ctx, sess.ID, agent, modelID)
		if err != nil {
			return err
		}
	}
	if message := strings.TrimSpace(strings.Join(positional, " ")); message != "" {
		return a.sendPrompt(ctx, sess.ID, message, *wait, *timeout, *asJSON)
	}
	reports, err := a.Daemon.ListReports(ctx, proj.ID, chatUpdates)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.Out, map[string]any{"session": sess, "reports": nonNilSlice(reports)})
	}
	if _, err := fmt.Fprintf(a.Out, "%s %s (%s)\n", sess.Title, sess.ID, sess.OrchestratorAgent); err != nil {
		return err
	}
	if len(reports) == 0 {
		_, err = fmt.Fprintln(a.Out, "No session updates yet.")
		return err
	}
	for _, r := range reports {
		pending := ""
		if r.DeliveredAt == nil {
			pending = " (new)"
		}
		summary := strings.Join(strings.Fields(r.Summary), " ")
		if _, err := fmt.Fprintf(a.Out, "%s  %s%s  %s: %s\n", r.CreatedAt.Local().Format("15:04"), r.SessionTitle, pending, r.Kind, summary); err != nil {
			return err
		}
	}
	return nil
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
