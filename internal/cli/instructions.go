package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/stuart/reeve/internal/store"
)

const instructionsUsage = "usage: reeve instructions show [--version <n>] [--json] | edit [--file <path>|-] | history [--json]"

// instructions shows, edits or lists the versions of the current project's
// standing instructions, which every orchestrator and worker brief includes.
func (a *App) instructions(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usageError(instructionsUsage)
	}
	switch args[0] {
	case "show":
		return a.instructionsShow(ctx, args[1:])
	case "edit":
		return a.instructionsEdit(ctx, args[1:])
	case "history":
		return a.instructionsHistory(ctx, args[1:])
	default:
		return usageError(instructionsUsage)
	}
}

// currentProject is the project whose root contains the working directory.
func (a *App) currentProject(ctx context.Context) (*store.Project, error) {
	projects, err := a.Daemon.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	proj := projectForDir(projects, a.Cwd)
	if proj == nil {
		return nil, fmt.Errorf("no Reeve project contains %s", a.Cwd)
	}
	return proj, nil
}

func (a *App) instructionsShow(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("instructions show", flag.ContinueOnError)
	version := fs.Int("version", 0, "show a past version")
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return usageError(instructionsUsage)
	}
	proj, err := a.currentProject(ctx)
	if err != nil {
		return err
	}
	in, err := a.Daemon.GetInstructions(ctx, proj.ID, *version)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.Out, in)
	}
	if in.Body == "" {
		_, err = fmt.Fprintf(a.Out, "No instructions for %s. Add some with: reeve instructions edit\n", proj.Name)
		return err
	}
	_, err = fmt.Fprintf(a.Out, "%s\n", in.Body)
	return err
}

func (a *App) instructionsEdit(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("instructions edit", flag.ContinueOnError)
	file := fs.String("file", "", "read the new instructions from a file, or - for standard input")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return usageError(instructionsUsage)
	}
	proj, err := a.currentProject(ctx)
	if err != nil {
		return err
	}
	current, err := a.Daemon.GetInstructions(ctx, proj.ID, 0)
	if err != nil {
		return err
	}
	var body string
	switch *file {
	case "":
		body, err = a.editInEditor(ctx, current.Body)
	case "-":
		body, err = readAll(a.In)
	default:
		var b []byte
		b, err = os.ReadFile(*file)
		body = string(b)
	}
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) == current.Body {
		_, err = fmt.Fprintf(a.Out, "instructions unchanged (version %d)\n", current.Version)
		return err
	}
	saved, err := a.Daemon.UpdateInstructions(ctx, proj.ID, body, current.Version)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(a.Out, "saved instructions for %s as version %d\n", proj.Name, saved.Version)
	return err
}

// editInEditor writes text to a temporary file, opens it in the editor and
// returns what the user saved.
func (a *App) editInEditor(ctx context.Context, text string) (string, error) {
	if a.Editor == nil {
		return "", errors.New("no editor available; set $EDITOR or pass --file")
	}
	dir, err := os.MkdirTemp("", "reeve-instructions-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "INSTRUCTIONS.md")
	if text != "" {
		text += "\n"
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return "", err
	}
	if err := a.Editor(ctx, path); err != nil {
		return "", fmt.Errorf("editor: %w", err)
	}
	b, err := os.ReadFile(path)
	return string(b), err
}

func readAll(r io.Reader) (string, error) {
	if r == nil {
		return "", errors.New("no standard input")
	}
	b, err := io.ReadAll(r)
	return string(b), err
}

func (a *App) instructionsHistory(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("instructions history", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return usageError(instructionsUsage)
	}
	proj, err := a.currentProject(ctx)
	if err != nil {
		return err
	}
	versions, err := a.Daemon.ListInstructionVersions(ctx, proj.ID)
	if err != nil {
		return err
	}
	if *asJSON {
		if versions == nil {
			versions = []*store.Instructions{}
		}
		return writeJSON(a.Out, versions)
	}
	for _, v := range versions {
		first, _, _ := strings.Cut(v.Body, "\n")
		if first == "" {
			first = "(cleared)"
		}
		if _, err := fmt.Fprintf(a.Out, "v%d  %s  %d bytes  %s\n", v.Version, v.CreatedAt.Local().Format("2006-01-02 15:04"), len(v.Body), first); err != nil {
			return err
		}
	}
	return nil
}
