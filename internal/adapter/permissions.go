package adapter

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/stuart/reeve/internal/config"
)

// worktreeBuildCommands are the build and test commands a worktree_auto
// worker may run without a prompt, as command prefixes. Each takes trailing
// arguments.
var worktreeBuildCommands = []string{
	"go build",
	"go test",
	"go vet",
	"gofmt",
	"make",
	"npm test",
	"npm run",
	"npm ci",
}

// worktreePaths returns the absolute spellings of a worktree path that a
// path-scoped permission rule must cover: the path as given and, when it
// differs, the path with symlinks resolved. On macOS /var and /tmp are
// symlinks into /private, and a CLI may report either form.
func worktreePaths(dir string) []string {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil || filepath.Dir(abs) == abs {
		return nil
	}
	paths := []string{abs}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != abs && filepath.Dir(resolved) != resolved {
		paths = append(paths, resolved)
	}
	return paths
}

// claudePermissionRules returns the permissions.allow rules for a Claude run.
// Every tier may read its worktree. worktree_auto may also edit files inside
// it and run the build and test commands. Claude spells an absolute path in a
// rule with a leading "//".
func claudePermissionRules(safety, workDir string) []string {
	if safety != config.SafetyReadOnly && safety != config.SafetyWorktreeAuto {
		return nil
	}
	var rules []string
	for _, p := range worktreePaths(workDir) {
		rules = append(rules, "Read(/"+p+"/**)")
		if safety == config.SafetyWorktreeAuto {
			rules = append(rules, "Edit(/"+p+"/**)")
		}
	}
	if safety == config.SafetyWorktreeAuto {
		for _, c := range worktreeBuildCommands {
			rules = append(rules, "Bash("+c+")", "Bash("+c+" *)")
		}
	}
	return rules
}

// claudeSettings returns the --settings document for a Claude run, or nil
// when no explicit rules are needed (such as the full tier).
//
// In worktree_auto, Bash commands are both allowlisted by prefix and confined
// to Claude Code's OS-level filesystem sandbox (Seatbelt on macOS, bubblewrap
// on Linux) with allowUnsandboxedCommands disabled so allowed build or test
// commands cannot write outside the worktree.
func claudeSettings(safety, workDir string) map[string]any {
	rules := claudePermissionRules(safety, workDir)
	if len(rules) == 0 {
		return nil
	}
	settings := map[string]any{
		"permissions": map[string]any{"allow": rules},
	}
	if safety == config.SafetyWorktreeAuto {
		settings["sandbox"] = map[string]any{
			"enabled":                  true,
			"autoAllowBashIfSandboxed": false,
			"allowUnsandboxedCommands": false,
		}
	}
	return settings
}

// agyReadRules lets an Antigravity run read anything in its worktree,
// including the .git file of a linked worktree, which headless plan and auto
// modes otherwise refuse. A read_file rule on a directory covers its tree.
func agyReadRules(workDir string) []string {
	var rules []string
	for _, p := range worktreePaths(workDir) {
		rules = append(rules, "read_file("+p+")")
	}
	return rules
}

// hostSessionEnvPrefixes name variables that describe a Claude Code session
// the daemon itself was started from. A worker that inherits them behaves as
// that session's child: CLAUDE_CODE_BRIDGE_CHILD_HELD_TO_AUTO, for one,
// replaces the --permission-mode reeve asks for, and the messaging token is a
// credential for the host session. Entries ending in "_" are prefixes.
var hostSessionEnvPrefixes = []string{
	"CLAUDECODE",
	"CLAUDE_PID",
	"CLAUDE_CODE_ENTRYPOINT",
	"CLAUDE_CODE_EXECPATH",
	"CLAUDE_CODE_SIMPLE",
	"CLAUDE_CODE_BRIDGE_",
	"CLAUDE_CODE_CHILD_",
	"CLAUDE_CODE_HOST_",
	"CLAUDE_CODE_MESSAGING_",
	"CLAUDE_CODE_SESSION_",
	"CLAUDE_CODE_STARTER_",
	"CLAUDE_CODE_SDK_",
	"CLAUDE_AGENT_SDK_",
}

func isHostSessionVar(name string) bool {
	for _, p := range hostSessionEnvPrefixes {
		if strings.HasSuffix(p, "_") {
			if strings.HasPrefix(name, p) {
				return true
			}
		} else if name == p {
			return true
		}
	}
	return false
}

// childEnv returns the environment for an agent subprocess: the daemon's own
// environment less any host Claude Code session variables, then extra on top.
// A variable set in extra is kept even if it names a host session variable,
// because the user configured it for that agent.
func childEnv(extra map[string]string) []string {
	base := os.Environ()
	env := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if isHostSessionVar(name) {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

// permissionDenial is one tool call a headless CLI refused without asking.
type permissionDenial struct {
	Tool   string
	Target string
}

func (d permissionDenial) String() string {
	if d.Target == "" {
		return d.Tool
	}
	return d.Tool + " " + d.Target
}

// formatDenials gives the orchestrator one line naming each refused tool and
// its path or command, deduplicating repeated refusals while preserving order.
func formatDenials(agent string, denials []permissionDenial) string {
	parts := make([]string, 0, len(denials))
	seen := make(map[string]struct{}, len(denials))
	for _, d := range denials {
		s := d.String()
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		parts = append(parts, s)
	}
	return agent + " was denied permission in headless mode: " + strings.Join(parts, "; ")
}

// denialTarget picks the path or command a tool call acted on.
func denialTarget(input map[string]any) string {
	for _, key := range []string{"file_path", "notebook_path", "path", "command", "pattern", "url"} {
		if s, _ := input[key].(string); strings.TrimSpace(s) != "" {
			return truncateTarget(strings.TrimSpace(s))
		}
	}
	return ""
}

func truncateTarget(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	const max = 160
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}
