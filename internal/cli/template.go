package cli

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/stuart/reeve/internal/config"
)

const templateUsage = `usage: reeve template list [--json]
       reeve template run <name> --session <id> [--worktree <name>] [--wait] [--timeout 5m] [--json] [extra instructions...]`

func (a *App) template(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usageError("%s", templateUsage)
	}
	switch args[0] {
	case "list":
		return a.templateList(ctx, args[1:])
	case "run":
		return a.templateRun(ctx, args[1:])
	default:
		return usageError("%s", templateUsage)
	}
}

func (a *App) templateList(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("template list", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) > 0 {
		return usageError("usage: reeve template list [--json]")
	}
	// Templates from the current project's .reeve/config.toml apply too.
	projectID := ""
	if projects, err := a.Daemon.ListProjects(ctx); err == nil {
		if p := projectForDir(projects, a.Cwd); p != nil {
			projectID = p.ID
		}
	}
	templates, err := a.Daemon.ListTemplates(ctx, projectID)
	if err != nil {
		return err
	}
	if templates == nil {
		templates = []config.NamedTemplate{}
	}
	if *asJSON {
		return writeJSON(a.Out, templates)
	}
	if len(templates) == 0 {
		_, err := fmt.Fprintln(a.Out, "No templates configured. Add [templates.<name>] to your config.")
		return err
	}
	tw := tabwriter.NewWriter(a.Out, 0, 0, 2, ' ', 0)
	for _, t := range templates {
		agent := t.Agent
		if t.Model != "" {
			agent += "/" + t.Model
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", t.Name, agent, t.Description)
	}
	return tw.Flush()
}

func (a *App) templateRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("template run", flag.ContinueOnError)
	session := fs.String("session", "", "session whose orchestrator runs the template (required)")
	worktree := fs.String("worktree", "", "worktree for the delegated agent to use")
	wait := fs.Bool("wait", false, "wait for the turn to finish and print its output")
	timeout := fs.Duration("timeout", 0, "with --wait, give up after this long (exit 124)")
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) == 0 || *session == "" {
		return usageError("%s", templateUsage)
	}
	name, extra := positional[0], strings.Join(positional[1:], " ")
	sess, _, err := a.Daemon.GetSession(ctx, *session)
	if err != nil {
		return fmt.Errorf("session %s: %w", *session, err)
	}
	prompt, err := a.Daemon.RenderTemplate(ctx, sess.ProjectID, name, extra, *worktree)
	if err != nil {
		return err
	}
	return a.sendPrompt(ctx, sess.ID, prompt, *wait, *timeout, *asJSON)
}
