package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
)

const outputsUsage = "usage: reeve outputs [ls [--json]] | get <path> [-o file] | put <path> <file|-> | rm <path>"

// outputs manages the current project's outputs: deliverables such as
// reports that agents save with files_put.
func (a *App) outputs(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return a.outputsList(ctx, nil)
	}
	switch args[0] {
	case "ls":
		return a.outputsList(ctx, args[1:])
	case "get":
		return a.outputsGet(ctx, args[1:])
	case "put":
		if len(args) != 3 {
			return usageError(outputsUsage)
		}
		content, err := a.readInput(args[2])
		if err != nil {
			return err
		}
		proj, err := a.currentProject(ctx)
		if err != nil {
			return err
		}
		out, err := a.Daemon.UploadOutput(ctx, proj.ID, args[1], content)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(a.Out, "saved %s (%d bytes)\n", out.Path, out.Size)
		return err
	case "rm":
		if len(args) != 2 {
			return usageError(outputsUsage)
		}
		proj, err := a.currentProject(ctx)
		if err != nil {
			return err
		}
		if err := a.Daemon.DeleteOutput(ctx, proj.ID, args[1]); err != nil {
			return err
		}
		_, err = fmt.Fprintf(a.Out, "removed %s\n", args[1])
		return err
	default:
		return usageError(outputsUsage)
	}
}

// readInput reads a file, or standard input for "-".
func (a *App) readInput(name string) ([]byte, error) {
	if name == "-" {
		if a.In == nil {
			return nil, fmt.Errorf("no standard input")
		}
		return io.ReadAll(a.In)
	}
	return os.ReadFile(name)
}

func (a *App) outputsList(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("outputs ls", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print JSON")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return usageError(outputsUsage)
	}
	proj, err := a.currentProject(ctx)
	if err != nil {
		return err
	}
	list, dir, err := a.Daemon.ListOutputs(ctx, proj.ID)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.Out, list)
	}
	if len(list) == 0 {
		_, err := fmt.Fprintf(a.Out, "No outputs yet. Folder: %s\n", dir)
		return err
	}
	tw := tabwriter.NewWriter(a.Out, 0, 0, 2, ' ', 0)
	for _, o := range list {
		by := o.AgentID
		if by == "" {
			by = "you"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", o.Path, humanBytes(o.Size), by, o.UpdatedAt.Local().Format("2 Jan 15:04"))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(a.Out, "Folder: %s\n", dir)
	return err
}

func (a *App) outputsGet(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("outputs get", flag.ContinueOnError)
	dst := fs.String("o", "", "write to this file instead of standard output")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return usageError(outputsUsage)
	}
	proj, err := a.currentProject(ctx)
	if err != nil {
		return err
	}
	body, err := a.Daemon.DownloadOutput(ctx, proj.ID, positional[0])
	if err != nil {
		return err
	}
	if *dst == "" || *dst == "-" {
		_, err = a.Out.Write(body)
		return err
	}
	return os.WriteFile(*dst, body, 0o600)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
