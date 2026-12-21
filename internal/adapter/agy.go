package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stuart/reeve/internal/config"
)

type AntigravityAdapter struct {
	cfg config.AgentConfig
}

func NewAntigravity(cfg config.AgentConfig) *AntigravityAdapter {
	if cfg.Binary == "" {
		cfg.Binary = "agy"
	}
	return &AntigravityAdapter{cfg: cfg}
}

func (a *AntigravityAdapter) ID() string   { return "agy" }
func (a *AntigravityAdapter) Pool() string { return a.cfg.Pool }
func (a *AntigravityAdapter) Health(_ context.Context) HealthStatus {
	return checkBinaryHealth("agy", a.cfg.Pool, a.cfg.Binary)
}

// ListModels runs `agy models`, which prints "id<TAB>Display Name" per line.
func (a *AntigravityAdapter) ListModels(ctx context.Context) ([]string, error) {
	binary, err := resolveBinary(a.cfg.Binary)
	if err != nil {
		return nil, err
	}
	out, err := runCapturedCommand(ctx, binary, []string{"models"}, a.cfg.Env)
	if err != nil {
		return nil, fmt.Errorf("list agy models: %w", err)
	}
	return parseAgyModels(out), nil
}

func parseAgyModels(stdout string) []string {
	models := make([]string, 0)
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if tab := strings.IndexByte(line, '\t'); tab >= 0 {
			line = line[:tab]
		}
		models = append(models, line)
	}
	return DedupeModels(models)
}

var _ ModelLister = (*AntigravityAdapter)(nil)

func (a *AntigravityAdapter) Run(ctx context.Context, req RunRequest, emit func(StreamEvent)) (_ *RunResult, runErr error) {
	prompt := req.Prompt
	if strings.TrimSpace(req.SystemAppend) != "" {
		prompt = req.SystemAppend + "\n\n" + prompt
	}

	args := []string{"-p", prompt, "--output-format", "stream-json"}
	if req.ResumeExternalID != "" {
		args = append(args, "--conversation", req.ResumeExternalID)
	}
	model := req.Model
	if model == "" {
		model = a.cfg.DefaultModel
	}
	if model != "" {
		args = append(args, "--model", model)
	}

	var allowRules, denyRules []string
	safety := req.SafetyTier
	if safety == "" {
		safety = a.cfg.DefaultSafety
	}
	switch safety {
	case config.SafetyReadOnly:
		args = append(args, "--mode", "plan", "--sandbox")
		allowRules = append(allowRules, agyReadOnlyCommandRules...)
	case config.SafetyWorktreeAuto:
		// In headless (-p) mode, --mode accept-edits still auto-denies shell
		// commands because there is no TTY to prompt. Use --mode auto inside
		// --sandbox so worktree workers can edit files and run tests. Auto
		// mode approves tools that have no rule, so withheld reeve tools get
		// explicit deny rules below.
		args = append(args, "--mode", "auto", "--sandbox")
	case config.SafetyFull:
		args = append(args, "--mode", "auto", "--dangerously-skip-permissions")
	}
	if safety == config.SafetyReadOnly || safety == config.SafetyWorktreeAuto {
		// Reading its own worktree never needs a prompt. Without this rule
		// headless plan and auto modes refuse paths such as a linked
		// worktree's .git file, and the run ends with no output.
		allowRules = append(allowRules, agyReadRules(req.WorkDir)...)
	}
	if req.MCPURL != "" && safety != config.SafetyFull {
		for _, name := range allowedReeveMCPTools(req.Role, req.MergeNeedsApproval, req.ProjectCoordinator) {
			allowRules = append(allowRules, "mcp(reeve/"+name+")")
		}
		// Deny rules win over auto mode, so a direct workspace_merge always
		// waits for a human even when agy would otherwise approve the call.
		for _, name := range ClaudeWithheldTools(req.MergeNeedsApproval) {
			denyRules = append(denyRules, "mcp(reeve/"+name+")")
		}
	}
	if len(allowRules) > 0 || len(denyRules) > 0 {
		permissions := map[string]any{"allow": allowRules}
		if len(denyRules) > 0 {
			permissions["deny"] = denyRules
		}
		settingsJSON, err := json.Marshal(map[string]any{
			"permissions": permissions,
		})
		if err != nil {
			return nil, fmt.Errorf("marshal agy settings: %w", err)
		}
		args = append(args, "--settings", string(settingsJSON))
	}

	// Inject workspace-scoped .agents/mcp_config.json without dirtying git status.
	if req.MCPURL != "" && req.WorkDir != "" {
		cleanup, err := injectAntigravityMCP(ctx, req.WorkDir, req.MCPURL, req.EnsureExclude)
		if err != nil {
			return nil, fmt.Errorf("inject agy mcp config: %w", err)
		}
		defer func() {
			if err := cleanup(); err != nil {
				runErr = errors.Join(runErr, fmt.Errorf("restore agy mcp config: %w", err))
			}
		}()
	}

	args = append(args, a.cfg.ExtraArgs...)
	args = append(args, req.ExtraArgs...)
	env := mergeEnv(a.cfg.Env, req.Env)

	result := &RunResult{}
	var textBuf strings.Builder
	var state agyStreamState
	stderrText, err := runJSONLCommand(ctx, a.cfg.Binary, args, req.WorkDir, env, func(line string) {
		a.parseLine(line, result, &textBuf, &state, emit)
	}, req.OnProcessStart)
	if sig := ParseRateLimitHint(stderrText, time.Now().UTC()); sig != nil {
		result.RateLimits = append(result.RateLimits, *sig)
		if emit != nil {
			emit(StreamEvent{Kind: "rate_limit", RateLimit: sig})
		}
	}
	if result.FinalOutput == "" {
		result.FinalOutput = strings.TrimSpace(textBuf.String())
	}
	if len(state.deniedTargets) > 0 {
		msg := formatDenials("agy", state.deniedTargets)
		if err != nil {
			if emit != nil {
				emit(StreamEvent{Kind: "error", Text: msg})
			}
			return result, fmt.Errorf("%s (%w)", msg, err)
		}
		if diagErr := state.terminalError(result.FinalOutput, stderrText); diagErr != nil {
			if emit != nil {
				emit(StreamEvent{Kind: "error", Text: diagErr.Error()})
			}
			return result, diagErr
		}
		if emit != nil {
			emit(StreamEvent{Kind: "error", Text: msg})
		}
		result.FinalOutput += "\n\n" + msg
		return result, nil
	}
	if err == nil {
		if diagErr := state.terminalError(result.FinalOutput, stderrText); diagErr != nil {
			if emit != nil {
				emit(StreamEvent{Kind: "error", Text: diagErr.Error()})
			}
			return result, diagErr
		}
	}
	return result, err
}

// agyReadOnlyCommandRules grants read-only git inspection commands in
// headless --mode plan runs so code review and exploration workers are not
// silently auto-denied when inspecting commits or diffs.
//
// agy matches command rules by word prefix, so every rule also allows any
// trailing arguments. Branch access is limited to the --list and
// --show-current forms, which git refuses to combine with -d, -D, -m, -c or
// -f. The diff, log and show rules still accept --output=<file>; --sandbox
// confines that write to the workspace, and agy has no argument-level rule
// that could refuse it.
var agyReadOnlyCommandRules = []string{
	"command(git status)",
	"command(git log)",
	"command(git show)",
	"command(git diff)",
	"command(git branch --list)",
	"command(git branch --show-current)",
	"command(git rev-parse)",
	"command(git ls-files)",
}

type agyStreamState struct {
	resultStatus  string
	resultError   string
	deniedActions []string
	// deniedTargets holds each refused tool call with its path or command,
	// from the tool step's permission error.
	deniedTargets []permissionDenial
}

// agyPermissionErrorRe matches the error agy gives a tool step that headless
// mode refused, such as: permission check failed for read_file "/wt/.git".
var agyPermissionErrorRe = regexp.MustCompile(`permission check failed for (\S+) ("(?:[^"\\]|\\.)*")`)

func (s *agyStreamState) recordDenial(toolName, message string, toolInfo map[string]any) {
	if s == nil {
		return
	}
	if m := agyPermissionErrorRe.FindStringSubmatch(message); m != nil {
		target, err := strconv.Unquote(m[2])
		if err != nil {
			target = strings.Trim(m[2], `"`)
		}
		s.deniedTargets = append(s.deniedTargets, permissionDenial{Tool: m[1], Target: truncateTarget(target)})
		return
	}
	if !strings.Contains(strings.ToLower(message), "denied permission") {
		return
	}
	params, _ := toolInfo["parameters"].(map[string]any)
	var target string
	for _, key := range []string{"Path", "AbsolutePath", "TargetFile", "File", "CommandLine", "Command"} {
		if v, _ := params[key].(string); strings.TrimSpace(v) != "" {
			target = truncateTarget(v)
			break
		}
	}
	s.deniedTargets = append(s.deniedTargets, permissionDenial{Tool: toolName, Target: target})
}

func (s *agyStreamState) terminalError(finalOutput, stderrText string) error {
	if s.resultStatus != "" && !strings.EqualFold(s.resultStatus, "SUCCESS") {
		if s.resultError != "" {
			return fmt.Errorf("agy returned status %s: %s", s.resultStatus, s.resultError)
		}
		if stderrText != "" {
			return fmt.Errorf("agy returned status %s: %s", s.resultStatus, stderrText)
		}
		return fmt.Errorf("agy returned status %s", s.resultStatus)
	}
	if len(s.deniedTargets) > 0 && finalOutput == "" {
		return errors.New(formatDenials("agy", s.deniedTargets))
	}
	if len(s.deniedActions) > 0 && finalOutput == "" {
		msg := fmt.Sprintf("agy produced no output: headless mode auto-denied %s", strings.Join(s.deniedActions, ", "))
		if stderrText != "" {
			return fmt.Errorf("%s (%s)", msg, stderrText)
		}
		return errors.New(msg)
	}
	return nil
}

func (a *AntigravityAdapter) parseLine(line string, res *RunResult, textBuf *strings.Builder, state *agyStreamState, emit func(StreamEvent)) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return
	}
	if cid, ok := raw["conversation_id"].(string); ok && cid != "" {
		res.ExternalID = cid
	}

	evName, _ := raw["event"].(string)
	switch evName {
	case "step_update":
		su, _ := raw["step_update"].(map[string]any)
		if su == nil {
			return
		}
		if cid, ok := su["conversation_id"].(string); ok && cid != "" {
			res.ExternalID = cid
		}
		if td, ok := su["text_delta"].(string); ok && td != "" {
			textBuf.WriteString(td)
			if emit != nil {
				emit(StreamEvent{Kind: "text", Text: td})
			}
		}
		if th, ok := su["thinking_delta"].(string); ok && th != "" && emit != nil {
			emit(StreamEvent{Kind: "thought", Text: th})
		}
		if toolName, ok := su["tool_name"].(string); ok && toolName != "" {
			stepState, _ := su["state"].(string)
			toolInfo, _ := su["tool_info"].(map[string]any)
			switch stepState {
			case "", "ACTIVE":
				if emit != nil {
					emit(StreamEvent{Kind: "tool_call", ToolName: toolName, ToolArgs: agyToolArgs(su, toolInfo)})
				}
			case "ERROR":
				if msg := agyToolError(toolInfo); msg != "" {
					state.recordDenial(toolName, msg, toolInfo)
					if emit != nil {
						emit(StreamEvent{Kind: "error", ToolName: toolName, Text: msg})
					}
				}
			}
		}
		return

	case "result":
		rr, _ := raw["result"].(map[string]any)
		if rr == nil {
			return
		}
		if cid, ok := rr["conversation_id"].(string); ok && cid != "" {
			res.ExternalID = cid
		}
		if resp, ok := rr["response"].(string); ok && resp != "" {
			res.FinalOutput = strings.TrimSpace(resp)
		}
		if state != nil {
			if st, ok := rr["status"].(string); ok && st != "" {
				state.resultStatus = st
			}
			if errStr, ok := rr["error"].(string); ok && errStr != "" {
				state.resultError = errStr
			}
			if denied, ok := rr["denied_actions"].([]any); ok {
				for _, item := range denied {
					m, _ := item.(map[string]any)
					if m == nil {
						continue
					}
					action, _ := m["action"].(string)
					display, _ := m["display_name"].(string)
					switch {
					case display != "" && action != "" && !strings.EqualFold(display, action):
						state.deniedActions = append(state.deniedActions, fmt.Sprintf("%s (%s)", display, action))
					case display != "":
						state.deniedActions = append(state.deniedActions, display)
					case action != "":
						state.deniedActions = append(state.deniedActions, action)
					}
				}
			}
		}
		if uMap, ok := rr["usage"].(map[string]any); ok {
			u := UsageDelta{
				InputTokens:     asInt64(uMap["input_tokens"]),
				OutputTokens:    asInt64(uMap["output_tokens"]),
				ThinkingTokens:  asInt64(uMap["thinking_tokens"]),
				CacheReadTokens: asInt64(uMap["cache_read_tokens"]),
			}
			res.Usage.Add(u)
			if emit != nil {
				emit(StreamEvent{Kind: "usage", Usage: &u})
			}
		}
		return
	}

	// Fallback for flat `--output-format json` objects.
	if resp, ok := raw["response"].(string); ok && resp != "" {
		res.FinalOutput = strings.TrimSpace(resp)
		textBuf.WriteString(resp)
		if emit != nil {
			emit(StreamEvent{Kind: "text", Text: resp})
		}
	}
	if uMap, ok := raw["usage"].(map[string]any); ok {
		u := UsageDelta{
			InputTokens:     asInt64(uMap["input_tokens"]),
			OutputTokens:    asInt64(uMap["output_tokens"]),
			ThinkingTokens:  asInt64(uMap["thinking_tokens"]),
			CacheReadTokens: asInt64(uMap["cache_read_tokens"]),
		}
		res.Usage.Add(u)
		if emit != nil {
			emit(StreamEvent{Kind: "usage", Usage: &u})
		}
	}
}

func agyToolArgs(su, toolInfo map[string]any) string {
	var raw any
	if toolInfo != nil {
		raw = toolInfo["parameters"]
	}
	if raw == nil {
		raw = su["tool_args"]
	}
	if raw == nil {
		return ""
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return ""
	}
	return string(b)
}

func agyToolError(toolInfo map[string]any) string {
	if toolInfo == nil {
		return ""
	}
	errObj, _ := toolInfo["error"].(map[string]any)
	if errObj == nil {
		return ""
	}
	msg, _ := errObj["message"].(string)
	return strings.TrimSpace(msg)
}

const (
	agyConfigName  = "mcp_config.json"
	agyStagingDir  = ".reeve-mcp"
	agyReplacement = agyStagingDir + "/injected.json"
	agyBackup      = agyStagingDir + "/original.json"
)

func injectAntigravityMCP(ctx context.Context, workDir, mcpURL string, ensureExclude func(context.Context, string, string) error) (func() error, error) {
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.Mkdir(".agents", 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	dirInfo, err := root.Lstat(".agents")
	if err != nil {
		return nil, err
	}
	if !dirInfo.IsDir() {
		return nil, fmt.Errorf(".agents must be a real directory")
	}
	dir, err := root.OpenRoot(".agents")
	if err != nil {
		return nil, err
	}
	lock, err := dir.Open(".")
	if err != nil {
		dir.Close()
		return nil, err
	}
	release := func() {
		lock.Close()
		dir.Close()
	}
	installed := false
	defer func() {
		if !installed {
			release()
		}
	}()
	openedDir, err := lock.Stat()
	if err != nil || !os.SameFile(dirInfo, openedDir) {
		return nil, fmt.Errorf("cannot safely open .agents directory")
	}
	// Lock the directory inode so aliases and separate daemon processes share
	// the exclusion. Never wait on a parent run that may be delegating here.
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("Antigravity is already using this worktree's MCP config. Choose another agent or worktree, or retry when the run finishes")
		}
		return nil, fmt.Errorf("lock .agents directory: %w", err)
	}

	doc := map[string]json.RawMessage{}
	servers := map[string]json.RawMessage{}
	previous, err := dir.Lstat(agyConfigName)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if previous != nil {
		if !previous.Mode().IsRegular() {
			return nil, fmt.Errorf(".agents/%s must be a regular file", agyConfigName)
		}
		file, err := dir.OpenFile(agyConfigName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		opened, err := file.Stat()
		if err != nil || !os.SameFile(previous, opened) {
			file.Close()
			return nil, fmt.Errorf("cannot safely read .agents/%s", agyConfigName)
		}
		data, err := io.ReadAll(file)
		file.Close()
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &doc); err != nil || doc == nil {
			return nil, fmt.Errorf(".agents/%s must contain a JSON object", agyConfigName)
		}
		if field, ok := doc["mcpServers"]; ok {
			if err := json.Unmarshal(field, &servers); err != nil || servers == nil {
				return nil, fmt.Errorf(".agents/%s mcpServers must be a JSON object", agyConfigName)
			}
		}
	}

	if ensureExclude != nil {
		paths := []string{".agents/" + agyConfigName, ".agents/" + agyStagingDir}
		cmd := exec.CommandContext(ctx, "git", "ls-files", "--cached", "--", paths[0], paths[1])
		cmd.Dir = workDir
		tracked, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("check whether Antigravity config paths are tracked: %w", err)
		}
		if len(tracked) > 0 {
			return nil, errors.New("Antigravity MCP config paths are tracked. Choose another agent")
		}
		for _, path := range paths {
			if err := ensureExclude(ctx, workDir, path); err != nil {
				return nil, err
			}
		}
	}
	// timeoutSeconds replaces both Antigravity's connect limit and its
	// 180 s per-call limit.
	entry, err := json.Marshal(map[string]any{"serverUrl": mcpURL, "timeoutSeconds": MCPToolTimeoutSec})
	if err != nil {
		return nil, err
	}
	servers["reeve"] = entry
	doc["mcpServers"], err = json.Marshal(servers)
	if err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := dir.Mkdir(agyStagingDir, 0o700); err != nil {
		return nil, fmt.Errorf("check .agents/%s for an existing Antigravity config backup before retrying: %w", agyStagingDir, err)
	}
	defer func() {
		if !installed {
			_ = dir.Remove(agyReplacement)
			_ = dir.Remove(agyBackup)
			_ = dir.Remove(agyStagingDir)
		}
	}()
	f, err := dir.OpenFile(agyReplacement, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, writeErr := f.Write(out)
	injected, statErr := f.Stat()
	if err := errors.Join(writeErr, statErr, f.Close()); err != nil {
		return nil, err
	}
	if previous != nil {
		if !sameAntigravityConfig(dir, previous) {
			return nil, fmt.Errorf(".agents/%s changed during setup", agyConfigName)
		}
		if err := dir.Link(agyConfigName, agyBackup); err != nil {
			return nil, err
		}
		if err := dir.Rename(agyReplacement, agyConfigName); err != nil {
			return nil, err
		}
	} else if err := dir.Link(agyReplacement, agyConfigName); err != nil {
		return nil, err
	}
	installed = true
	return func() error {
		defer release()
		if !sameAntigravityConfig(dir, injected) {
			return fmt.Errorf(".agents/%s changed during the run. Inspect .agents/%s before retrying", agyConfigName, agyStagingDir)
		}
		if previous != nil {
			if err := dir.Rename(agyBackup, agyConfigName); err != nil {
				return err
			}
		} else if err := errors.Join(dir.Remove(agyConfigName), dir.Remove(agyReplacement)); err != nil {
			return err
		}
		return dir.Remove(agyStagingDir)
	}, nil
}

func sameAntigravityConfig(dir *os.Root, expected os.FileInfo) bool {
	current, err := dir.Lstat(agyConfigName)
	return err == nil && os.SameFile(expected, current) && expected.Size() == current.Size() && expected.ModTime().Equal(current.ModTime())
}
