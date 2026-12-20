package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stuart/reeve/internal/config"
)

type OpenCodeAdapter struct {
	cfg config.AgentConfig
}

func NewOpenCode(cfg config.AgentConfig) *OpenCodeAdapter {
	if cfg.Binary == "" {
		cfg.Binary = "opencode"
	}
	return &OpenCodeAdapter{cfg: cfg}
}

func (a *OpenCodeAdapter) ID() string   { return "opencode" }
func (a *OpenCodeAdapter) Pool() string { return a.cfg.Pool }
func (a *OpenCodeAdapter) Health(_ context.Context) HealthStatus {
	return checkBinaryHealth("opencode", a.cfg.Pool, a.cfg.Binary)
}

// ListModels runs `opencode models`, which prints one model ID per line.
func (a *OpenCodeAdapter) ListModels(ctx context.Context) ([]string, error) {
	binary, err := resolveBinary(a.cfg.Binary)
	if err != nil {
		return nil, err
	}
	out, err := runCapturedCommand(ctx, binary, []string{"models"}, a.cfg.Env)
	if err != nil {
		return nil, fmt.Errorf("list opencode models: %w", err)
	}
	return parseLineModels(out), nil
}

func parseLineModels(stdout string) []string {
	return DedupeModels(strings.Split(stdout, "\n"))
}

var _ ModelLister = (*OpenCodeAdapter)(nil)

func (a *OpenCodeAdapter) Run(ctx context.Context, req RunRequest, emit func(StreamEvent)) (*RunResult, error) {
	prompt := req.Prompt
	if strings.TrimSpace(req.SystemAppend) != "" {
		prompt = req.SystemAppend + "\n\n" + prompt
	}

	args := []string{"run", "--format", "json", "--archived"}
	if req.ResumeExternalID != "" {
		args = append(args, "--session", req.ResumeExternalID)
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
	if safety == config.SafetyWorktreeAuto || safety == config.SafetyFull {
		args = append(args, "--auto")
	}
	args = append(args, a.cfg.ExtraArgs...)
	args = append(args, req.ExtraArgs...)
	args = append(args, "--", prompt)

	env := mergeEnv(a.cfg.Env, req.Env)
	if req.MCPURL != "" {
		tmpCfg, err := writeTempOpenCodeConfig(req.MCPURL)
		if err != nil {
			return nil, fmt.Errorf("write opencode mcp config: %w", err)
		}
		defer os.Remove(tmpCfg)
		if env == nil {
			env = make(map[string]string)
		}
		env["OPENCODE_CONFIG"] = tmpCfg
	}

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

func (a *OpenCodeAdapter) parseLine(line string, res *RunResult, textBuf *strings.Builder, emit func(StreamEvent)) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		return
	}
	if sid, ok := raw["sessionID"].(string); ok && sid != "" {
		res.ExternalID = sid
	}
	evType, _ := raw["type"].(string)
	part, _ := raw["part"].(map[string]any)

	switch evType {
	case "text":
		txt, _ := part["text"].(string)
		if txt != "" {
			textBuf.WriteString(txt)
			if emit != nil {
				emit(StreamEvent{Kind: "text", Text: txt})
			}
		}
	case "tool_use":
		name, _ := part["tool"].(string)
		state, _ := part["state"].(map[string]any)
		inBytes, _ := json.Marshal(state["input"])
		if emit != nil {
			emit(StreamEvent{Kind: "tool_call", ToolName: name, ToolArgs: string(inBytes)})
		}
	case "step_finish":
		tokens, _ := part["tokens"].(map[string]any)
		if tokens != nil {
			cache, _ := tokens["cache"].(map[string]any)
			u := UsageDelta{
				InputTokens:      asInt64(tokens["input"]),
				OutputTokens:     asInt64(tokens["output"]),
				ThinkingTokens:   asInt64(tokens["reasoning"]),
				CacheReadTokens:  asInt64(cache["read"]),
				CacheWriteTokens: asInt64(cache["write"]),
			}
			res.Usage.Add(u)
			if emit != nil {
				emit(StreamEvent{Kind: "usage", Usage: &u})
			}
		}
	}
}

func writeTempOpenCodeConfig(mcpURL string) (string, error) {
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"mcp": map[string]any{
			"reeve": map[string]any{
				"type":    "remote",
				"url":     mcpURL,
				"enabled": true,
			},
		},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp("", "reeve-opencode-*.json")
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
