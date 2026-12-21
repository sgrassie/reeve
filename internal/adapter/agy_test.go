package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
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

func TestAntigravitySafetyTierAndSettingsArguments(t *testing.T) {
	t.Run("read_only_worker_with_mcp", func(t *testing.T) {
		args := captureAgentArguments(t, func(cfg config.AgentConfig) AgentAdapter { return NewAntigravity(cfg) }, RunRequest{
			Role:       store.RoleWorker,
			SafetyTier: config.SafetyReadOnly,
			MCPURL:     "http://127.0.0.1/mcp/test",
			Prompt:     "review commit",
		})
		if !strings.Contains(args, "--mode\nplan\n--sandbox\n") {
			t.Fatalf("expected --mode plan --sandbox, got:\n%s", args)
		}
		allow := extractAgyAllowRules(t, args)
		for _, want := range []string{"command(git log)", "command(git diff)", "mcp(reeve/model_list)", "mcp(reeve/memory_search)"} {
			if !slices.Contains(allow, want) {
				t.Fatalf("missing allow rule %q in %v", want, allow)
			}
		}
		if slices.Contains(allow, "command(git branch)") {
			t.Fatalf("bare git branch rule would allow -D, -m and -f: %v", allow)
		}
		if !slices.Contains(allow, "command(git branch --list)") {
			t.Fatalf("missing git branch --list rule in %v", allow)
		}
		for _, deny := range []string{"mcp(reeve/fleet_delegate)", "mcp(reeve/workspace_merge)"} {
			if slices.Contains(allow, deny) {
				t.Fatalf("unexpected orchestrator rule %q in worker allow list %v", deny, allow)
			}
		}
	})

	t.Run("read_only_orchestrator_merge_approval", func(t *testing.T) {
		for _, mergeApproval := range []bool{false, true} {
			args := captureAgentArguments(t, func(cfg config.AgentConfig) AgentAdapter { return NewAntigravity(cfg) }, RunRequest{
				Role:               store.RoleOrchestrator,
				SafetyTier:         config.SafetyReadOnly,
				MCPURL:             "http://127.0.0.1/mcp/test",
				MergeNeedsApproval: mergeApproval,
				Prompt:             "coordinate",
			})
			allow := extractAgyAllowRules(t, args)
			if !slices.Contains(allow, "mcp(reeve/fleet_delegate)") {
				t.Fatalf("orchestrator missing fleet_delegate in %v", allow)
			}
			hasMerge := slices.Contains(allow, "mcp(reeve/workspace_merge)")
			if hasMerge != mergeApproval {
				t.Fatalf("mergeNeedsApproval=%v: workspace_merge allowed=%v, want %v", mergeApproval, hasMerge, mergeApproval)
			}
		}
	})

	t.Run("worktree_auto", func(t *testing.T) {
		args := captureAgentArguments(t, func(cfg config.AgentConfig) AgentAdapter { return NewAntigravity(cfg) }, RunRequest{
			Role:       store.RoleWorker,
			SafetyTier: config.SafetyWorktreeAuto,
			MCPURL:     "http://127.0.0.1/mcp/test",
			Prompt:     "implement fix",
		})
		if !strings.Contains(args, "--mode\nauto\n--sandbox\n") {
			t.Fatalf("expected --mode auto --sandbox for worktree_auto, got:\n%s", args)
		}
		if strings.Contains(args, "--dangerously-skip-permissions") {
			t.Fatalf("worktree_auto should not bypass permissions:\n%s", args)
		}
		allow := extractAgyAllowRules(t, args)
		if !slices.Contains(allow, "mcp(reeve/memory_put)") {
			t.Fatalf("expected MCP allow rules for worktree_auto, got %v", allow)
		}
	})

	t.Run("worktree_auto denies withheld merge", func(t *testing.T) {
		for _, mergeApproval := range []bool{false, true} {
			args := captureAgentArguments(t, func(cfg config.AgentConfig) AgentAdapter { return NewAntigravity(cfg) }, RunRequest{
				Role:               store.RoleOrchestrator,
				SafetyTier:         config.SafetyWorktreeAuto,
				MCPURL:             "http://127.0.0.1/mcp/test",
				MergeNeedsApproval: mergeApproval,
				Prompt:             "orchestrate",
			})
			denied := slices.Contains(extractAgyRules(t, args, "deny"), "mcp(reeve/workspace_merge)")
			if denied == mergeApproval {
				t.Fatalf("mergeNeedsApproval=%v: workspace_merge denied=%v, want %v", mergeApproval, denied, !mergeApproval)
			}
		}
	})

	t.Run("full", func(t *testing.T) {
		args := captureAgentArguments(t, func(cfg config.AgentConfig) AgentAdapter { return NewAntigravity(cfg) }, RunRequest{
			Role:       store.RoleWorker,
			SafetyTier: config.SafetyFull,
			MCPURL:     "http://127.0.0.1/mcp/test",
			Prompt:     "full access",
		})
		if !strings.Contains(args, "--mode\nauto\n--dangerously-skip-permissions\n") {
			t.Fatalf("expected --mode auto --dangerously-skip-permissions for full, got:\n%s", args)
		}
		if strings.Contains(args, "--settings\n") {
			t.Fatalf("full tier should not emit redundant --settings:\n%s", args)
		}
	})
}

func extractAgyAllowRules(t *testing.T, args string) []string {
	t.Helper()
	return extractAgyRules(t, args, "allow")
}

func extractAgyRules(t *testing.T, args, kind string) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(args, "\n"), "\n")
	for i := 0; i < len(lines)-1; i++ {
		if lines[i] != "--settings" {
			continue
		}
		var doc struct {
			Permissions map[string][]string `json:"permissions"`
		}
		if err := json.Unmarshal([]byte(lines[i+1]), &doc); err != nil {
			t.Fatalf("invalid --settings JSON %q: %v", lines[i+1], err)
		}
		return doc.Permissions[kind]
	}
	t.Fatalf("--settings not found in arguments:\n%s", args)
	return nil
}

func TestAntigravityStreamToolEventsAndDeniedActions(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "agy")
	script := `#!/bin/sh
cat <<'EOF'
{"event":"init","conversation_id":"conv-denied"}
{"event":"step_update","step_update":{"conversation_id":"conv-denied","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"git log -1"}}}}
{"event":"step_update","step_update":{"conversation_id":"conv-denied","step_index":2,"state":"ERROR","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"git log -1"},"error":{"type":"TOOL_ERROR","message":"user denied permission"}}}}
{"event":"result","result":{"conversation_id":"conv-denied","status":"SUCCESS","response":"","usage":{"input_tokens":100,"output_tokens":20},"denied_actions":[{"action":"command","display_name":"Bash"}]}}
EOF
echo 'jetski: no output produced — a tool required the "command" permission' >&2
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	var events []StreamEvent
	ad := NewAntigravity(config.AgentConfig{Binary: binary, Pool: "agy-sub"})
	res, err := ad.Run(t.Context(), RunRequest{
		Prompt:     "check git",
		SafetyTier: config.SafetyReadOnly,
	}, func(ev StreamEvent) {
		events = append(events, ev)
	})
	if err == nil {
		t.Fatalf("expected error when agy exits 0 with denied_actions and empty output, got res=%+v", res)
	}
	if err.Error() != "agy was denied permission in headless mode: run_command git log -1" {
		t.Fatalf("expected the denied tool and command in error, got %v", err)
	}
	if res.ExternalID != "conv-denied" || res.Usage.InputTokens != 100 {
		t.Fatalf("expected conversation ID and usage to be preserved, got %+v", res)
	}

	var toolCalls, errEvents []StreamEvent
	for _, ev := range events {
		switch ev.Kind {
		case "tool_call":
			toolCalls = append(toolCalls, ev)
		case "error":
			errEvents = append(errEvents, ev)
		}
	}
	if len(toolCalls) != 1 {
		t.Fatalf("expected 1 tool_call event (no duplicate on ERROR), got %d: %+v", len(toolCalls), toolCalls)
	}
	if toolCalls[0].ToolName != "run_command" || toolCalls[0].ToolArgs != `{"CommandLine":"git log -1"}` {
		t.Fatalf("unexpected tool_call event: %+v", toolCalls[0])
	}
	if len(errEvents) != 2 || errEvents[0].Text != "user denied permission" || !strings.Contains(errEvents[1].Text, "run_command git log -1") {
		t.Fatalf("expected tool error and terminal denied_actions error events, got %+v", errEvents)
	}
}

func TestAntigravityNonSuccessStatusReturnsError(t *testing.T) {
	ag := NewAntigravity(config.AgentConfig{Pool: "agy-sub"})
	var res RunResult
	var buf strings.Builder
	var state agyStreamState
	ag.parseLine(`{"event":"result","result":{"conversation_id":"conv-err","status":"FAILED","error":"quota exceeded"}}`, &res, &buf, &state, nil)
	err := state.terminalError(res.FinalOutput, "")
	if err == nil || !strings.Contains(err.Error(), "FAILED") || !strings.Contains(err.Error(), "quota exceeded") {
		t.Fatalf("expected FAILED status error, got %v", err)
	}
}
