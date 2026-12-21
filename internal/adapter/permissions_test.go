package adapter

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

// gitWorktreeDir returns a fresh git repository in t.TempDir(). On macOS the
// path sits under /var, a symlink to /private/var, so both spellings of it
// must be covered by any path-scoped rule.
func gitWorktreeDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "git", "init", "-q")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, out)
	}
	return dir
}

// worktreeSpellings returns the given path and its symlink-resolved form.
func worktreeSpellings(t *testing.T, dir string) []string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if resolved == dir {
		return []string{dir}
	}
	return []string{dir, resolved}
}

type claudeSettingsDoc struct {
	Permissions map[string][]string `json:"permissions"`
	Sandbox     *struct {
		Enabled                  bool `json:"enabled"`
		AutoAllowBashIfSandboxed bool `json:"autoAllowBashIfSandboxed"`
		AllowUnsandboxedCommands bool `json:"allowUnsandboxedCommands"`
	} `json:"sandbox"`
}

func extractClaudeSettings(t *testing.T, args string) *claudeSettingsDoc {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(args, "\n"), "\n")
	for i := 0; i < len(lines)-1; i++ {
		if lines[i] != "--settings" {
			continue
		}
		var doc claudeSettingsDoc
		if err := json.Unmarshal([]byte(lines[i+1]), &doc); err != nil {
			t.Fatalf("invalid --settings JSON %q: %v", lines[i+1], err)
		}
		return &doc
	}
	return nil
}

func extractClaudeSettingsRules(t *testing.T, args, kind string) []string {
	t.Helper()
	doc := extractClaudeSettings(t, args)
	if doc == nil {
		return nil
	}
	return doc.Permissions[kind]
}

func claudeArgs(t *testing.T, req RunRequest) string {
	t.Helper()
	return captureAgentArguments(t, func(cfg config.AgentConfig) AgentAdapter { return NewClaude(cfg) }, req)
}

func TestClaudeWorktreeAutoAllowsEditsAndBuildsInItsWorktree(t *testing.T) {
	wt := gitWorktreeDir(t)
	args := claudeArgs(t, RunRequest{
		Role:       store.RoleWorker,
		SafetyTier: config.SafetyWorktreeAuto,
		WorkDir:    wt,
		MCPURL:     "http://127.0.0.1/mcp/test",
		Prompt:     "implement",
	})
	if strings.Contains(args, "--dangerously-skip-permissions") || strings.Contains(args, "bypassPermissions") {
		t.Fatalf("worktree_auto must not bypass permissions:\n%s", args)
	}
	if !strings.Contains(args, "--permission-mode\nacceptEdits\n") {
		t.Fatalf("expected acceptEdits for worktree_auto:\n%s", args)
	}
	allow := extractClaudeSettingsRules(t, args, "allow")
	for _, p := range worktreeSpellings(t, wt) {
		for _, tool := range []string{"Read", "Edit"} {
			want := tool + "(/" + p + "/**)"
			if !slices.Contains(allow, want) {
				t.Errorf("missing %q in allow rules %v", want, allow)
			}
		}
	}
	for _, want := range []string{"Bash(go build *)", "Bash(go test *)", "Bash(go vet *)", "Bash(make *)", "Bash(npm test *)", "Bash(npm run *)"} {
		if !slices.Contains(allow, want) {
			t.Errorf("missing build command rule %q in %v", want, allow)
		}
	}
	for _, rule := range allow {
		if rule == "Bash" || rule == "Edit" || rule == "Write" || strings.Contains(rule, "(*)") || strings.HasPrefix(rule, "Edit(//**") {
			t.Errorf("unscoped rule %q in %v", rule, allow)
		}
	}
	// The scoped MCP allowlist is unchanged.
	if !strings.Contains(args, "mcp__reeve__memory_put") {
		t.Fatalf("missing reeve MCP tools:\n%s", args)
	}
	// Allowed build commands run inside Claude's OS-level sandbox so they
	// cannot write outside the worktree.
	doc := extractClaudeSettings(t, args)
	if doc == nil || doc.Sandbox == nil {
		t.Fatalf("worktree_auto must configure Claude's OS-level sandbox:\n%s", args)
	}
	if !doc.Sandbox.Enabled || doc.Sandbox.AutoAllowBashIfSandboxed || doc.Sandbox.AllowUnsandboxedCommands {
		t.Fatalf("unexpected sandbox config: %+v", *doc.Sandbox)
	}
}

func TestClaudeReadOnlyAllowsReadsButNoWrites(t *testing.T) {
	wt := gitWorktreeDir(t)
	for _, role := range []string{store.RoleWorker, store.RoleOrchestrator} {
		t.Run(role, func(t *testing.T) {
			args := claudeArgs(t, RunRequest{
				Role:       role,
				SafetyTier: config.SafetyReadOnly,
				WorkDir:    wt,
				MCPURL:     "http://127.0.0.1/mcp/test",
				Prompt:     "review",
			})
			allow := extractClaudeSettingsRules(t, args, "allow")
			for _, p := range worktreeSpellings(t, wt) {
				if want := "Read(/" + p + "/**)"; !slices.Contains(allow, want) {
					t.Errorf("missing %q in %v", want, allow)
				}
			}
			for _, rule := range allow {
				if strings.HasPrefix(rule, "Edit") || strings.HasPrefix(rule, "Write") || strings.HasPrefix(rule, "Bash") {
					t.Errorf("read_only must not allow %q", rule)
				}
			}
			if strings.Contains(args, "acceptEdits") || strings.Contains(args, "--dangerously-skip-permissions") {
				t.Fatalf("read_only must not accept edits:\n%s", args)
			}
		})
	}
}

func TestClaudeFullTierUnchanged(t *testing.T) {
	args := claudeArgs(t, RunRequest{
		Role:       store.RoleWorker,
		SafetyTier: config.SafetyFull,
		WorkDir:    gitWorktreeDir(t),
		Prompt:     "full",
	})
	if !strings.Contains(args, "--dangerously-skip-permissions") {
		t.Fatalf("full tier should still skip permissions:\n%s", args)
	}
}

// TestChildEnvDropsHostClaudeSession reproduces the claude worktree_auto
// failure: a reeved started from inside a Claude Code session passed that
// session's variables to every worker, and CLAUDE_CODE_BRIDGE_CHILD_HELD_TO_AUTO
// overrode --permission-mode so Write was refused inside the worktree.
func TestChildEnvDropsHostClaudeSession(t *testing.T) {
	for k, v := range map[string]string{
		"CLAUDECODE":                            "1",
		"CLAUDE_CODE_BRIDGE_CHILD_HELD_TO_AUTO": "1",
		"CLAUDE_CODE_CHILD_SESSION":             "1",
		"CLAUDE_CODE_SESSION_ID":                "host-session",
		"CLAUDE_CODE_ENTRYPOINT":                "claude-desktop",
		"CLAUDE_CODE_MESSAGING_TOKEN":           "secret",
		"CLAUDE_CODE_HOST_SESSION_ID":           "host",
		"CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT":     "7",
		"REEVE_TEST_UNRELATED":                  "kept",
	} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "agent")
	envPath := filepath.Join(dir, "env.txt")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nenv > \"$REEVE_TEST_ENV\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ad := NewClaude(config.AgentConfig{Binary: binary, Env: map[string]string{"REEVE_TEST_ENV": envPath, "CLAUDE_CODE_SIMPLE": "configured"}})
	if _, err := ad.Run(t.Context(), RunRequest{Prompt: "x", SafetyTier: config.SafetyWorktreeAuto, WorkDir: dir}, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	for _, gone := range []string{"CLAUDECODE", "CLAUDE_CODE_BRIDGE_CHILD_HELD_TO_AUTO", "CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CODE_HOST_SESSION_ID"} {
		if _, ok := env[gone]; ok {
			t.Errorf("host session variable %s leaked to the worker", gone)
		}
	}
	if env["CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT"] != "7" || env["REEVE_TEST_UNRELATED"] != "kept" {
		t.Errorf("user variables dropped: %v", env)
	}
	if env["CLAUDE_CODE_SIMPLE"] != "configured" {
		t.Errorf("variable set in reeve's agent config was dropped: %q", env["CLAUDE_CODE_SIMPLE"])
	}
}

func fakeClaude(t *testing.T, stream string) *ClaudeAdapter {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "claude")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\ncat <<'EOF'\n"+stream+"\nEOF\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return NewClaude(config.AgentConfig{Binary: binary})
}

func TestClaudePermissionDenialsReachTheOrchestrator(t *testing.T) {
	const stream = `{"type":"system","subtype":"init","session_id":"s1","model":"m"}
{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"I need write access.","permission_denials":[{"tool_name":"Write","tool_use_id":"t1","tool_input":{"file_path":"/wt/internal/store/session_title.go","content":"package store"}},{"tool_name":"Bash","tool_use_id":"t2","tool_input":{"command":"go test ./internal/store/..."}}]}`
	var errs []string
	res, err := fakeClaude(t, stream).Run(t.Context(), RunRequest{Prompt: "x"}, func(ev StreamEvent) {
		if ev.Kind == "error" {
			errs = append(errs, ev.Text)
		}
	})
	if err != nil {
		t.Fatalf("a run with output should not fail: %v", err)
	}
	want := "claude was denied permission in headless mode: Write /wt/internal/store/session_title.go; Bash go test ./internal/store/..."
	if len(errs) != 1 || errs[0] != want {
		t.Fatalf("error events = %q, want %q", errs, want)
	}
	if !strings.HasPrefix(res.FinalOutput, "I need write access.") || !strings.Contains(res.FinalOutput, want) {
		t.Fatalf("final output should carry the denial for the orchestrator: %q", res.FinalOutput)
	}
}

func TestClaudePermissionDenialWithNoOutputFails(t *testing.T) {
	const stream = `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","result":"","permission_denials":[{"tool_name":"Edit","tool_input":{"file_path":"/wt/a.go"}}]}`
	_, err := fakeClaude(t, stream).Run(t.Context(), RunRequest{Prompt: "x"}, nil)
	if err == nil || err.Error() != "claude was denied permission in headless mode: Edit /wt/a.go" {
		t.Fatalf("err = %v", err)
	}
}

func agyArgs(t *testing.T, req RunRequest) string {
	t.Helper()
	return captureAgentArguments(t, func(cfg config.AgentConfig) AgentAdapter { return NewAntigravity(cfg) }, req)
}

// TestAntigravityAllowsReadsInItsWorktreeAtEveryTier reproduces the agy
// failure: headless auto and plan modes refused read_file on the worktree's
// .git file because no read_file rule covered the worktree.
func TestAntigravityAllowsReadsInItsWorktreeAtEveryTier(t *testing.T) {
	for _, tier := range []string{config.SafetyReadOnly, config.SafetyWorktreeAuto} {
		t.Run(tier, func(t *testing.T) {
			wt := gitWorktreeDir(t)
			args := agyArgs(t, RunRequest{
				Role:       store.RoleWorker,
				SafetyTier: tier,
				WorkDir:    wt,
				MCPURL:     "http://127.0.0.1/mcp/test",
				Prompt:     "inspect",
			})
			allow := extractAgyAllowRules(t, args)
			for _, p := range worktreeSpellings(t, wt) {
				if want := "read_file(" + p + ")"; !slices.Contains(allow, want) {
					t.Errorf("missing %q in %v", want, allow)
				}
			}
			for _, rule := range allow {
				if strings.HasPrefix(rule, "write_file") || rule == "read_file(/)" || rule == "read_file(*)" {
					t.Errorf("unexpected rule %q", rule)
				}
			}
			if strings.Contains(args, "--dangerously-skip-permissions") {
				t.Fatalf("%s must not bypass permissions:\n%s", tier, args)
			}
		})
	}
	t.Run("without MCP", func(t *testing.T) {
		wt := gitWorktreeDir(t)
		args := agyArgs(t, RunRequest{Role: store.RoleWorker, SafetyTier: config.SafetyReadOnly, WorkDir: wt, Prompt: "inspect"})
		if !slices.Contains(extractAgyAllowRules(t, args), "read_file("+wt+")") {
			t.Fatalf("read rule missing when no MCP server is attached:\n%s", args)
		}
	})
}

func TestAntigravityDeniedReadNamesToolAndPath(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "agy")
	script := `#!/bin/sh
cat <<'EOF'
{"event":"step_update","step_update":{"conversation_id":"c1","state":"ACTIVE","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/wt/.git"}}}}
{"event":"step_update","step_update":{"conversation_id":"c1","state":"ERROR","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/wt/.git"},"error":{"type":"TOOL_ERROR","message":"permission check failed for read_file \"/wt/.git\": user denied permission for read_file(/wt/.git)\nDo not attempt to circumvent this denial."}}}}
{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"","denied_actions":[{"action":"read_file","display_name":"ReadFile"}]}}
EOF
echo 'jetski: no output produced — a tool required the "read_file" permission that headless mode cannot prompt for, so it was auto-denied. Alternatively, re-run with --dangerously-skip-permissions to auto-approve all tools.' >&2
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := NewAntigravity(config.AgentConfig{Binary: binary}).Run(t.Context(), RunRequest{Prompt: "x", SafetyTier: config.SafetyWorktreeAuto}, nil)
	want := "agy was denied permission in headless mode: read_file /wt/.git"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestAntigravityDeniedToolWithOutputReportsToOrchestrator(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "agy")
	script := `#!/bin/sh
cat <<'EOF'
{"event":"step_update","step_update":{"conversation_id":"c1","state":"ERROR","tool_name":"run_command","tool_info":{"name":"run_command","error":{"type":"TOOL_ERROR","message":"permission check failed for run_command \"git log --format=\\\"%H\\\"\": user denied permission"}}}}
{"event":"step_update","step_update":{"conversation_id":"c1","state":"ERROR","tool_name":"run_command","tool_info":{"name":"run_command","error":{"type":"TOOL_ERROR","message":"permission check failed for run_command \"git log --format=\\\"%H\\\"\": user denied permission"}}}}
{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"I could not inspect the commit log."}}
EOF
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var errEvents []string
	res, err := NewAntigravity(config.AgentConfig{Binary: binary}).Run(t.Context(), RunRequest{Prompt: "x", SafetyTier: config.SafetyReadOnly}, func(ev StreamEvent) {
		if ev.Kind == "error" {
			errEvents = append(errEvents, ev.Text)
		}
	})
	if err != nil {
		t.Fatalf("a run with output should not fail: %v", err)
	}
	want := `agy was denied permission in headless mode: run_command git log --format="%H"`
	if !strings.HasPrefix(res.FinalOutput, "I could not inspect the commit log.") || !strings.Contains(res.FinalOutput, want) {
		t.Fatalf("final output should carry the denial for the orchestrator: %q", res.FinalOutput)
	}
	if !slices.Contains(errEvents, want) {
		t.Fatalf("expected formatted denial in error events %q, want %q", errEvents, want)
	}
}

func TestWorktreePathsRejectsFilesystemRoot(t *testing.T) {
	if got := worktreePaths("/"); len(got) != 0 {
		t.Fatalf("worktreePaths(\"/\") = %v, want nil", got)
	}
	if got := agyReadRules("/"); len(got) != 0 {
		t.Fatalf("agyReadRules(\"/\") = %v, want nil", got)
	}
	for _, rule := range claudePermissionRules(config.SafetyWorktreeAuto, "/") {
		if strings.HasPrefix(rule, "Read(") || strings.HasPrefix(rule, "Edit(") {
			t.Errorf("root workDir must not produce path rule %q", rule)
		}
	}
}

func TestFormatDenialsDeduplicatesPreservingOrder(t *testing.T) {
	got := formatDenials("claude", []permissionDenial{
		{Tool: "Write", Target: "/wt/a.go"},
		{Tool: "Bash", Target: "go test ./..."},
		{Tool: "Write", Target: "/wt/a.go"},
	})
	want := "claude was denied permission in headless mode: Write /wt/a.go; Bash go test ./..."
	if got != want {
		t.Fatalf("formatDenials = %q, want %q", got, want)
	}
}

func TestClaudePermissionDenialPreservedOnNonZeroExit(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "claude")
	script := `#!/bin/sh
cat <<'EOF'
{"type":"result","subtype":"error","is_error":true,"session_id":"s1","result":"","permission_denials":[{"tool_name":"Write","tool_input":{"file_path":"/etc/hosts"}}]}
EOF
echo "permission error" >&2
exit 1
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var errEvents []string
	_, err := NewClaude(config.AgentConfig{Binary: binary}).Run(t.Context(), RunRequest{Prompt: "x"}, func(ev StreamEvent) {
		if ev.Kind == "error" {
			errEvents = append(errEvents, ev.Text)
		}
	})
	wantDiag := "claude was denied permission in headless mode: Write /etc/hosts"
	if err == nil || !strings.Contains(err.Error(), wantDiag) || !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("err = %v, want denial diagnostic and exit error", err)
	}
	if !slices.Contains(errEvents, wantDiag) {
		t.Fatalf("error events = %q, want %q", errEvents, wantDiag)
	}
}

func TestAntigravityPermissionDenialPreservedOnNonZeroExit(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "agy")
	script := `#!/bin/sh
cat <<'EOF'
{"event":"step_update","step_update":{"conversation_id":"c1","state":"ERROR","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/wt/.git"},"error":{"type":"TOOL_ERROR","message":"permission check failed for read_file \"/wt/.git\": user denied permission"}}}}
EOF
echo 'jetski: no output produced' >&2
exit 1
`
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var errEvents []string
	_, err := NewAntigravity(config.AgentConfig{Binary: binary}).Run(t.Context(), RunRequest{Prompt: "x", SafetyTier: config.SafetyWorktreeAuto}, func(ev StreamEvent) {
		if ev.Kind == "error" {
			errEvents = append(errEvents, ev.Text)
		}
	})
	wantDiag := "agy was denied permission in headless mode: read_file /wt/.git"
	if err == nil || !strings.Contains(err.Error(), wantDiag) || !strings.Contains(err.Error(), "exit status 1") {
		t.Fatalf("err = %v, want denial diagnostic and exit error", err)
	}
	if !slices.Contains(errEvents, wantDiag) {
		t.Fatalf("error events = %q, want %q", errEvents, wantDiag)
	}
}
