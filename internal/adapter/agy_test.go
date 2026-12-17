package adapter

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAntigravityMCPInjectionRejectsTrackedConfig(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, ".agents")
	if err := os.Mkdir(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, agyConfigName)
	original := `{"mcpServers":{}}`
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init"}, {"add", ".agents/" + agyConfigName}} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	_, err := injectAntigravityMCP(t.Context(), dir, "http://localhost/mcp/new", func(context.Context, string, string) error {
		t.Error("tracked config should be rejected before registering excludes")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "are tracked") {
		t.Fatalf("expected tracked config to be rejected, got %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != original {
		t.Fatalf("tracked config changed: %q (%v)", got, err)
	}
}

func TestAntigravityMCPInjectionRejectsOverlappingWorktree(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, ".agents")
	if err := os.Mkdir(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, agyConfigName)
	original := "{\"mcpServers\": {\"local\": {\"serverUrl\": \"http://local\"}}, \"revision\": 9007199254740993}\n"
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	cleanup, err := injectAntigravityMCP(t.Context(), dir, "http://reeve/mcp/first", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cleanup != nil {
			_ = cleanup()
		}
	})
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := injectAntigravityMCP(t.Context(), alias, "http://reeve/mcp/second", nil); err == nil || !strings.Contains(err.Error(), "Choose another agent or worktree") {
		t.Fatalf("expected actionable overlap error, got %v", err)
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(actual), "mcp/first") || !strings.Contains(string(actual), "http://local") || !strings.Contains(string(actual), "9007199254740993") {
		t.Fatalf("existing configuration or active URL lost: %s", actual)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected owner-only active configuration, got %v (%v)", info, err)
	}
	otherDir := t.TempDir()
	otherCleanup, err := injectAntigravityMCP(t.Context(), otherDir, "http://reeve/mcp/other", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := otherCleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(otherDir, ".agents", agyConfigName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fresh configuration should have been removed, got %v", err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	cleanup = nil
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
		t.Fatalf("original configuration metadata lost: before %v, after %v (%v)", before, after, err)
	}
	restored, err := os.ReadFile(path)
	if err != nil || string(restored) != original {
		t.Fatalf("original configuration not restored: %q (%v)", restored, err)
	}
	retry, err := injectAntigravityMCP(t.Context(), dir, "http://reeve/mcp/retry", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := retry(); err != nil {
		t.Fatal(err)
	}
}

func TestAntigravityMCPInjectionPreservesInvalidConfigAndSymlinks(t *testing.T) {
	for _, invalid := range []string{`invalid.json`, `null`, `{"mcpServers":[]}`} {
		t.Run(invalid, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".agents"), 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, ".agents", agyConfigName)
			if err := os.WriteFile(path, []byte(invalid), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := injectAntigravityMCP(t.Context(), dir, "http://localhost/mcp/new", nil); err == nil {
				t.Fatal("expected invalid configuration to be rejected")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != invalid {
				t.Fatalf("invalid configuration changed: %q (%v)", got, err)
			}
		})
	}
	for _, parentLink := range []bool{false, true} {
		dir, target := t.TempDir(), t.TempDir()
		targetConfig := filepath.Join(target, agyConfigName)
		if err := os.WriteFile(targetConfig, []byte(`{"mcpServers":{}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		link, destination := filepath.Join(dir, ".agents"), target
		if !parentLink {
			if err := os.Mkdir(link, 0o755); err != nil {
				t.Fatal(err)
			}
			link, destination = filepath.Join(link, agyConfigName), targetConfig
		}
		if err := os.Symlink(destination, link); err != nil {
			t.Fatal(err)
		}
		if _, err := injectAntigravityMCP(t.Context(), dir, "http://localhost/mcp/new", nil); err == nil {
			t.Fatal("expected symlink to be rejected")
		}
		if got, err := os.Readlink(link); err != nil || got != destination {
			t.Fatalf("symlink changed: %q (%v)", got, err)
		}
		if got, err := os.ReadFile(targetConfig); err != nil || string(got) != `{"mcpServers":{}}` {
			t.Fatalf("symlink target changed: %q (%v)", got, err)
		}
	}
}
