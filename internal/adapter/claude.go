package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

type ClaudeAdapter struct {
	cfg config.AgentConfig
}

func NewClaude(cfg config.AgentConfig) *ClaudeAdapter {
	if cfg.Binary == "" {
		cfg.Binary = "claude"
	}
	return &ClaudeAdapter{cfg: cfg}
}

func (a *ClaudeAdapter) ID() string   { return "claude" }
func (a *ClaudeAdapter) Pool() string { return a.cfg.Pool }
func (a *ClaudeAdapter) Health(_ context.Context) HealthStatus {
	return checkBinaryHealth("claude", a.cfg.Pool, a.cfg.Binary)
}

func (a *ClaudeAdapter) Run(ctx context.Context, req RunRequest, emit func(StreamEvent)) (*RunResult, error) {
	args := []string{"-p", req.Prompt, "--output-format", "stream-json", "--verbose"}

	if req.ResumeExternalID != "" {
		args = append(args, "--resume", req.ResumeExternalID)
	}
	model := req.Model
	if model == "" {
		model = a.cfg.DefaultModel
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if strings.TrimSpace(req.SystemAppend) != "" {
		args = append(args, "--append-system-prompt", req.SystemAppend)
	}

	safety := req.SafetyTier
	if safety == "" {
		safety = a.cfg.DefaultSafety
	}
	switch safety {
	case config.SafetyReadOnly:
		if req.Role == store.RoleOrchestrator && req.MCPURL != "" {
			args = append(args, "--permission-mode", "dontAsk", "--tools", "Read,Glob,Grep,ToolSearch")
		} else {
			args = append(args, "--permission-mode", "plan")
		}
	case config.SafetyWorktreeAuto:
		args = append(args, "--permission-mode", "acceptEdits")
	case config.SafetyFull:
		args = append(args, "--dangerously-skip-permissions")
	}
	// Scope explicit allow rules to the worktree. A permission mode alone is
	// not enough: an inherited setting or session can replace it, and a
	// headless run refuses anything it would have to ask about.
	if rules := claudePermissionRules(safety, req.WorkDir); len(rules) > 0 {
		settingsJSON, err := json.Marshal(map[string]any{"permissions": map[string]any{"allow": rules}})
		if err != nil {
			return nil, fmt.Errorf("marshal claude settings: %w", err)
		}
		args = append(args, "--settings", string(settingsJSON))
	}

	if req.MCPURL != "" {
		tmpFile, err := writeTempClaudeMCPConfig(req.MCPURL)
		if err != nil {
			return nil, fmt.Errorf("write claude mcp config: %w", err)
		}
		defer os.Remove(tmpFile)
		args = append(args, "--mcp-config", tmpFile)
		args = append(args, "--allowedTools", strings.Join(ClaudeAllowedTools(req.Role, req.MergeNeedsApproval, req.ProjectCoordinator), ","))
	}
	args = append(args, a.cfg.ExtraArgs...)
	args = append(args, req.ExtraArgs...)

	env := claudeEnv(a.cfg.Env, req.Env, req.MCPURL != "")
	result := &RunResult{}
	var textBuf strings.Builder

	stderrText, err := runJSONLCommand(ctx, a.cfg.Binary, args, req.WorkDir, env, func(line string) {
		a.parseLine(line, result, &textBuf, emit)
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
	if len(result.permissionDenials) > 0 {
		msg := formatDenials("claude", result.permissionDenials)
		if emit != nil {
			emit(StreamEvent{Kind: "error", Text: msg})
		}
		if err == nil && result.FinalOutput == "" {
			return result, errors.New(msg)
		}
		if result.FinalOutput == "" {
			result.FinalOutput = msg
		} else {
			result.FinalOutput += "\n\n" + msg
		}
	}
	return result, err
}

func (a *ClaudeAdapter) parseLine(line string, res *RunResult, textBuf *strings.Builder, emit func(StreamEvent)) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return
	}
	if sid, ok := raw["session_id"].(string); ok && sid != "" {
		res.ExternalID = sid
	}
	evType, _ := raw["type"].(string)

	switch evType {
	case "system":
		if subtype, _ := raw["subtype"].(string); subtype != "init" {
			return
		}
		if model, _ := raw["model"].(string); model != "" {
			res.Model = model
			if emit != nil {
				emit(StreamEvent{Kind: "model", Model: model})
			}
		}
	case "assistant":
		msg, _ := raw["message"].(map[string]any)
		blocks, _ := msg["content"].([]any)
		for _, b := range blocks {
			bm, _ := b.(map[string]any)
			bt, _ := bm["type"].(string)
			switch bt {
			case "text":
				if txt, _ := bm["text"].(string); txt != "" {
					textBuf.WriteString(txt)
					if emit != nil {
						emit(StreamEvent{Kind: "text", Text: txt})
					}
				}
			case "thinking":
				if txt, _ := bm["thinking"].(string); txt != "" && emit != nil {
					emit(StreamEvent{Kind: "thought", Text: txt})
				}
			case "tool_use":
				name, _ := bm["name"].(string)
				inBytes, _ := json.Marshal(bm["input"])
				if emit != nil {
					emit(StreamEvent{Kind: "tool_call", ToolName: name, ToolArgs: string(inBytes)})
				}
			}
		}
	case "result":
		if r, ok := raw["result"].(string); ok && r != "" {
			res.FinalOutput = r
		}
		if denials, ok := raw["permission_denials"].([]any); ok {
			for _, item := range denials {
				m, _ := item.(map[string]any)
				name, _ := m["tool_name"].(string)
				if name == "" {
					continue
				}
				input, _ := m["tool_input"].(map[string]any)
				res.permissionDenials = append(res.permissionDenials, permissionDenial{Tool: name, Target: denialTarget(input)})
			}
		}
		if uMap, ok := raw["usage"].(map[string]any); ok {
			u := UsageDelta{
				InputTokens:      asInt64(uMap["input_tokens"]),
				OutputTokens:     asInt64(uMap["output_tokens"]),
				CacheReadTokens:  asInt64(uMap["cache_read_input_tokens"]),
				CacheWriteTokens: asInt64(uMap["cache_creation_input_tokens"]),
			}
			res.Usage.Add(u)
			if emit != nil {
				emit(StreamEvent{Kind: "usage", Usage: &u})
			}
		}
	}
}

func writeTempClaudeMCPConfig(mcpURL string) (string, error) {
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"reeve": map[string]any{
				"type": "http",
				"url":  mcpURL,
			},
		},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp("", "reeve-claude-mcp-*.json")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

const claudeMCPIdleTimeoutEnv = "CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT"

// claudeEnv merges the configured and per-run environment. With an MCP server
// attached it also raises Claude Code's idle limit on MCP tool calls (five
// minutes for HTTP servers), which a silent fleet_wait or a slow local model
// call would otherwise hit. A value the user configured, in reeve's config or
// in the daemon's own environment, is kept. The overall limit,
// MCP_TOOL_TIMEOUT, defaults to about 28 hours and needs no change.
func claudeEnv(base, override map[string]string, withMCP bool) map[string]string {
	env := mergeEnv(base, override)
	if !withMCP {
		return env
	}
	if env == nil {
		env = make(map[string]string, 1)
	}
	_, configured := env[claudeMCPIdleTimeoutEnv]
	if _, inherited := os.LookupEnv(claudeMCPIdleTimeoutEnv); !configured && !inherited {
		env[claudeMCPIdleTimeoutEnv] = strconv.Itoa(MCPToolTimeoutSec * 1000)
	}
	return env
}

func mergeEnv(base, override map[string]string) map[string]string {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	default:
		return 0
	}
}

// allowedReeveMCPTools returns the bare tool names on the scoped reeve MCP
// server that an adapter should pre-allow for the given role.
func allowedReeveMCPTools(role string, mergeNeedsApproval, projectCoordinator bool) []string {
	names := []string{
		"model_list", "model_complete", "model_map",
		"memory_search", "memory_get", "memory_list", "memory_put",
		"workspace_list", "workspace_diff",
		"ask_user",
		"files_put", "files_list", "files_read",
	}
	if role == store.RoleOrchestrator {
		names = append(names,
			"fleet_list_agents", "fleet_recommend_agent", "fleet_delegate", "fleet_handoff",
			"fleet_task_status", "fleet_wait", "fleet_message_worker", "fleet_cancel",
			"memory_promote", "update_checklist",
			"workspace_checkpoint", "workspace_rollback",
		)
		if mergeNeedsApproval {
			// The call only queues a pending merge; the user's approval in
			// the TUI or Web UI is what lands it on the base branch.
			names = append(names, "workspace_merge")
		}
		if projectCoordinator {
			names = append(names, "project_list_sessions", "project_read_session", "project_start_session", "project_message_session")
		}
	}
	return names
}

// ClaudeAllowedTools returns the --allowedTools entries for the reeve MCP
// server for the given role. It must match the tools the scoped MCP server
// registers for that role, less ClaudeWithheldTools; a test in
// internal/mcpserver enforces this.
func ClaudeAllowedTools(role string, mergeNeedsApproval, projectCoordinator bool) []string {
	names := allowedReeveMCPTools(role, mergeNeedsApproval, projectCoordinator)
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = "mcp__reeve__" + n
	}
	return out
}

// ClaudeWithheldTools lists scoped-server tools deliberately left out of the
// Claude allowlist. workspace_merge is withheld while it would merge into the
// base branch directly, so that step always has a human decision behind it.
func ClaudeWithheldTools(mergeNeedsApproval bool) []string {
	if mergeNeedsApproval {
		return nil
	}
	return []string{"workspace_merge"}
}
