package tui

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type idleModel struct{}

func (idleModel) Init() tea.Cmd                       { return nil }
func (idleModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return idleModel{}, nil }
func (idleModel) View() string                        { return "idle" }

// Cancelling the context (for example on SIGTERM or SIGHUP in `reeve
// connect`) stops the program and restores the terminal.
func TestCancellingTheContextRestoresTheTerminal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	p := newProgram(ctx, idleModel{}, tea.WithInput(nil), tea.WithOutput(&out))
	done := make(chan error, 1)
	go func() { _, err := p.Run(); done <- err }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, tea.ErrProgramKilled) {
			t.Fatalf("err = %v, want ErrProgramKilled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("program did not stop when its context was cancelled")
	}
	if !strings.Contains(out.String(), "\x1b[?1049l") {
		t.Fatalf("alt screen was not left: %q", out.String())
	}
}
