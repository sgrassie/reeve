package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/config"
)

func fakeBinary(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseCodexModels(t *testing.T) {
	stdout := `{"models":[
		{"slug":"gpt-6.3-astra","visibility":"list"},
		{"slug":"gpt-hidden","visibility":"hide"},
		{"slug":"gpt-6.3-astra","visibility":"list"},
		{"slug":" gpt-6.3-mini ","visibility":"list"},
		{"slug":"","visibility":"list"},
		{"slug":"no-visibility"}
	]}`
	got, err := parseCodexModels(stdout)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"gpt-6.3-astra", "gpt-6.3-mini"}
	if !slices.Equal(got, want) {
		t.Fatalf("parseCodexModels = %v, want %v", got, want)
	}
	if _, err := parseCodexModels("not json"); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestParseLineModels(t *testing.T) {
	got := parseLineModels("anthropic/claude-fable-5\n\n openai/gpt-6 \nanthropic/claude-fable-5\n   \n")
	want := []string{"anthropic/claude-fable-5", "openai/gpt-6"}
	if !slices.Equal(got, want) {
		t.Fatalf("parseLineModels = %v, want %v", got, want)
	}
	if got := parseLineModels("\n \n"); got != nil {
		t.Fatalf("parseLineModels blank = %#v, want nil", got)
	}
}

func TestParseAgyModels(t *testing.T) {
	got := parseAgyModels("gemini-4-neon-high\tGemini Neon (High)\n\n gemini-4-neon-low\tGemini Neon (Low)\ngemini-4-neon-high\tAnother label\nno-tab-id\n")
	want := []string{"gemini-4-neon-high", "gemini-4-neon-low", "no-tab-id"}
	if !slices.Equal(got, want) {
		t.Fatalf("parseAgyModels = %v, want %v", got, want)
	}
}

func TestListModelsCommandsAndOutput(t *testing.T) {
	t.Run("codex", func(t *testing.T) {
		argsFile := filepath.Join(t.TempDir(), "args")
		bin := fakeBinary(t, `printf '%s\n' "$@" > "$ARGS_FILE"
printf '%s\n' '{"models":[{"slug":"gpt-6.3-astra","visibility":"list"},{"slug":"hidden","visibility":"hide"}]}'`)
		ad := NewCodex(config.AgentConfig{Binary: bin, Env: map[string]string{"ARGS_FILE": argsFile}})
		got, err := ad.ListModels(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, []string{"gpt-6.3-astra"}) {
			t.Fatalf("models = %v", got)
		}
		args, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(args) != "debug\nmodels\n" {
			t.Fatalf("codex args = %q", args)
		}
	})

	t.Run("opencode", func(t *testing.T) {
		argsFile := filepath.Join(t.TempDir(), "args")
		bin := fakeBinary(t, `printf '%s\n' "$@" > "$ARGS_FILE"
printf 'anthropic/claude-fable-5\nopenai/gpt-6\n'`)
		ad := NewOpenCode(config.AgentConfig{Binary: bin, Env: map[string]string{"ARGS_FILE": argsFile}})
		got, err := ad.ListModels(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, []string{"anthropic/claude-fable-5", "openai/gpt-6"}) {
			t.Fatalf("models = %v", got)
		}
		args, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(args) != "models\n" {
			t.Fatalf("opencode args = %q", args)
		}
	})

	t.Run("agy", func(t *testing.T) {
		bin := fakeBinary(t, `echo "Fetching available models..." >&2
printf 'gemini-4-neon-high\tGemini Neon (High)\n'`)
		ad := NewAntigravity(config.AgentConfig{Binary: bin})
		got, err := ad.ListModels(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, []string{"gemini-4-neon-high"}) {
			t.Fatalf("models = %v", got)
		}
	})

	t.Run("missing binary", func(t *testing.T) {
		ad := NewOpenCode(config.AgentConfig{Binary: filepath.Join(t.TempDir(), "missing")})
		if _, err := ad.ListModels(context.Background()); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("err = %v, want not found", err)
		}
	})

	t.Run("nonzero exit includes stderr", func(t *testing.T) {
		bin := fakeBinary(t, `echo "models unavailable" >&2
exit 3`)
		ad := NewAntigravity(config.AgentConfig{Binary: bin})
		if _, err := ad.ListModels(context.Background()); err == nil || !strings.Contains(err.Error(), "models unavailable") {
			t.Fatalf("err = %v, want stderr", err)
		}
	})
}

func TestListModelsTimeoutKillsProcessGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	bin := fakeBinary(t, `sleep 30 &
echo $! > "$PID_FILE"
wait`)
	ad := NewCodex(config.AgentConfig{Binary: bin, Env: map[string]string{"PID_FILE": pidFile}})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	_, err := ad.ListModels(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context deadline exceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("ListModels took %v after timeout", elapsed)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child process %d still alive after timeout", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestListModelsLargeCodexLine(t *testing.T) {
	// The real bundled catalog is about 900 KB on one line.
	visible := strings.Repeat(" ", 200*1024)
	bin := fakeBinary(t, `printf '{"models":[{"slug":"gpt-6.3-astra","visibility":"list","description":"`+visible+`"}]}\n'`)
	got, err := NewCodex(config.AgentConfig{Binary: bin}).ListModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"gpt-6.3-astra"}) {
		t.Fatalf("models = %v", got)
	}
}
