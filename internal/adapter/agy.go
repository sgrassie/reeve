package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stuart/mousagetes/internal/config"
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

func (a *AntigravityAdapter) Run(ctx context.Context, req RunRequest, emit func(StreamEvent)) (*RunResult, error) {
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

	safety := req.SafetyTier
	if safety == "" {
		safety = a.cfg.DefaultSafety
	}
	switch safety {
	case config.SafetyReadOnly:
		args = append(args, "--mode", "plan", "--sandbox")
	case config.SafetyWorktreeAuto:
		args = append(args, "--mode", "accept-edits", "--sandbox")
	case config.SafetyFull:
		args = append(args, "--mode", "auto")
	}

	// Inject workspace-scoped .agents/mcp_config.json without dirtying git status.
	if req.MCPURL != "" && req.WorkDir != "" {
		cleanup, err := injectAntigravityMCP(ctx, req.WorkDir, req.MCPURL, req.EnsureExclude)
		if err != nil {
			return nil, fmt.Errorf("inject agy mcp config: %w", err)
		}
		defer cleanup()
	}

	args = append(args, a.cfg.ExtraArgs...)
	args = append(args, req.ExtraArgs...)
	env := mergeEnv(a.cfg.Env, req.Env)

	result := &RunResult{}
	var textBuf strings.Builder
	stderrText, err := runJSONLCommand(ctx, a.cfg.Binary, args, req.WorkDir, env, func(line string) {
		a.parseLine(line, result, &textBuf, emit)
	})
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

func (a *AntigravityAdapter) parseLine(line string, res *RunResult, textBuf *strings.Builder, emit func(StreamEvent)) {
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
		if toolName, ok := su["tool_name"].(string); ok && toolName != "" && emit != nil {
			argsBytes, _ := json.Marshal(su["tool_args"])
			emit(StreamEvent{Kind: "tool_call", ToolName: toolName, ToolArgs: string(argsBytes)})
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

func injectAntigravityMCP(ctx context.Context, workDir, mcpURL string, ensureExclude func(context.Context, string, string) error) (func(), error) {
	relPath := ".agents/mcp_config.json"
	if ensureExclude != nil {
		if err := ensureExclude(ctx, workDir, relPath); err != nil {
			return nil, err
		}
	}
	fullPath := filepath.Join(workDir, relPath)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		return nil, err
	}
	prevData, prevErr := os.ReadFile(fullPath)

	doc := map[string]any{"mcpServers": map[string]any{}}
	if prevErr == nil {
		_ = json.Unmarshal(prevData, &doc)
		if _, ok := doc["mcpServers"].(map[string]any); !ok {
			doc["mcpServers"] = map[string]any{}
		}
	}
	servers := doc["mcpServers"].(map[string]any)
	servers["mousagetes"] = map[string]any{
		"serverUrl": mcpURL,
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(fullPath, out, 0o644); err != nil {
		return nil, err
	}
	return func() {
		if prevErr == nil {
			_ = os.WriteFile(fullPath, prevData, 0o644)
		} else {
			_ = os.Remove(fullPath)
		}
	}, nil
}
