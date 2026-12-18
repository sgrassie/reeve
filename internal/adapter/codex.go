package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/stuart/reeve/internal/config"
)

// codexMCPTokenEnv names the environment variable Codex reads the MCP bearer token from.
const codexMCPTokenEnv = "REEVE_MCP_TOKEN"

// splitMCPURL splits a scoped ".../mcp/<token>" URL into the bare endpoint
// (".../mcp/") and the run token. URLs without a token are returned unchanged.
func splitMCPURL(raw string) (baseURL, token string) {
	trimmed := strings.TrimRight(raw, "/")
	idx := strings.LastIndex(trimmed, "/")
	if idx < 0 || !strings.HasSuffix(trimmed[:idx], "/mcp") {
		return raw, ""
	}
	return trimmed[:idx+1], trimmed[idx+1:]
}

type CodexAdapter struct {
	cfg config.AgentConfig
}

func NewCodex(cfg config.AgentConfig) *CodexAdapter {
	if cfg.Binary == "" {
		cfg.Binary = "codex"
	}
	return &CodexAdapter{cfg: cfg}
}

func (a *CodexAdapter) ID() string   { return "codex" }
func (a *CodexAdapter) Pool() string { return a.cfg.Pool }
func (a *CodexAdapter) Health(_ context.Context) HealthStatus {
	return checkBinaryHealth("codex", a.cfg.Pool, a.cfg.Binary)
}

func (a *CodexAdapter) Run(ctx context.Context, req RunRequest, emit func(StreamEvent)) (*RunResult, error) {
	prompt := req.Prompt
	if strings.TrimSpace(req.SystemAppend) != "" {
		prompt = req.SystemAppend + "\n\n" + prompt
	}

	args := []string{"exec"}
	// --sandbox is an exec option and must precede the resume subcommand.
	safety := req.SafetyTier
	if safety == "" {
		safety = a.cfg.DefaultSafety
	}
	switch safety {
	case config.SafetyReadOnly:
		args = append(args, "--sandbox", "read-only")
	case config.SafetyWorktreeAuto:
		args = append(args, "--sandbox", "workspace-write")
	case config.SafetyFull:
		args = append(args, "--sandbox", "danger-full-access")
	}
	if req.ResumeExternalID != "" {
		args = append(args, "resume", req.ResumeExternalID)
	}
	args = append(args, "--json")

	model := req.Model
	if model == "" {
		model = a.cfg.DefaultModel
	}
	if model != "" {
		args = append(args, "-m", model)
	}

	env := mergeEnv(a.cfg.Env, req.Env)
	if req.MCPURL != "" {
		// Keep the run token out of argv (visible to every local user via ps):
		// point Codex at the bare endpoint and hand it the token via the environment.
		baseURL, token := splitMCPURL(req.MCPURL)
		args = append(args, "-c", fmt.Sprintf(`mcp_servers.reeve.url=%q`, baseURL))
		if token != "" {
			args = append(args, "-c", fmt.Sprintf(`mcp_servers.reeve.bearer_token_env_var=%q`, codexMCPTokenEnv))
			if env == nil {
				env = make(map[string]string, 1)
			}
			env[codexMCPTokenEnv] = token
		}
		args = append(args, "-c", fmt.Sprintf("mcp_servers.reeve.tool_timeout_sec=%d", MCPToolTimeoutSec))
	}
	args = append(args, a.cfg.ExtraArgs...)
	args = append(args, req.ExtraArgs...)
	args = append(args, "--", prompt)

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
	return result, err
}

func (a *CodexAdapter) parseLine(line string, res *RunResult, textBuf *strings.Builder, emit func(StreamEvent)) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return
	}
	evType, _ := raw["type"].(string)
	switch evType {
	case "thread.started":
		if tid, ok := raw["thread_id"].(string); ok && tid != "" {
			res.ExternalID = tid
		}
	case "item.completed":
		item, _ := raw["item"].(map[string]any)
		itemType, _ := item["type"].(string)
		switch itemType {
		case "agent_message":
			if txt, _ := item["text"].(string); txt != "" {
				textBuf.WriteString(txt)
				res.FinalOutput = txt
				if emit != nil {
					emit(StreamEvent{Kind: "text", Text: txt})
				}
			}
		case "command_execution":
			cmdStr, _ := item["command"].(string)
			if emit != nil {
				emit(StreamEvent{Kind: "tool_call", ToolName: "shell", ToolArgs: cmdStr})
			}
		}
	case "turn.completed":
		if uMap, ok := raw["usage"].(map[string]any); ok {
			u := UsageDelta{
				InputTokens:     asInt64(uMap["input_tokens"]),
				OutputTokens:    asInt64(uMap["output_tokens"]),
				CacheReadTokens: asInt64(uMap["cached_input_tokens"]),
			}
			res.Usage.Add(u)
			if emit != nil {
				emit(StreamEvent{Kind: "usage", Usage: &u})
			}
		}
	}

	// Capture Codex rate_limits telemetry whether top-level or nested under payload (event_msg/token_count).
	rl, _ := raw["rate_limits"].(map[string]any)
	if rl == nil {
		if payload, ok := raw["payload"].(map[string]any); ok {
			rl, _ = payload["rate_limits"].(map[string]any)
		}
	}
	if rl != nil {
		for winKey, mappedWin := range map[string]string{"primary": "5h", "secondary": "7d"} {
			if bucket, ok := rl[winKey].(map[string]any); ok {
				sig := RateLimitSignal{
					WindowKind: mappedWin,
					Source:     "cli_live",
				}
				if used, ok := bucket["used_percent"].(float64); ok {
					sig.UtilizationPct = &used
				}
				if ts := asInt64(bucket["resets_at"]); ts > 0 {
					t := time.Unix(ts, 0).UTC()
					sig.ResetsAt = &t
				}
				if sig.UtilizationPct != nil || sig.ResetsAt != nil {
					res.RateLimits = append(res.RateLimits, sig)
					if emit != nil {
						emit(StreamEvent{Kind: "rate_limit", RateLimit: &sig})
					}
				}
			}
		}
	}
}
