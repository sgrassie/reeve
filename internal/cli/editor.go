package cli

import (
	"context"
	"os"
	"os/exec"
	"strings"
)

// editorCommand is the user's editor: $VISUAL, then $EDITOR, then vi. The
// value may carry arguments, such as "code --wait".
func editorCommand(visual, editor string) []string {
	for _, v := range []string{visual, editor} {
		if f := strings.Fields(v); len(f) > 0 {
			return f
		}
	}
	return []string{"vi"}
}

// TerminalEditor opens a file in the user's editor on this terminal.
func TerminalEditor(ctx context.Context, path string) error {
	argv := editorCommand(os.Getenv("VISUAL"), os.Getenv("EDITOR"))
	cmd := exec.CommandContext(ctx, argv[0], append(argv[1:], path)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
