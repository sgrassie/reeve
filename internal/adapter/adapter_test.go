package adapter

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

func TestCodexResumeArguments(t *testing.T) {
	args := captureAgentArguments(t, func(cfg config.AgentConfig) AgentAdapter { return NewCodex(cfg) }, RunRequest{
		ResumeExternalID: "native-session",
		Model:            "custom-model",
		SafetyTier:       config.SafetyReadOnly,
		MCPURL:           "http://127.0.0.1/mcp/test",
		Prompt:           "second turn",
	})
	want := "exec\n--sandbox\nread-only\nresume\nnative-session\n--json\n-m\ncustom-model\n-c\nmcp_servers.reeve.url=\"http://127.0.0.1/mcp/\"\n-c\nmcp_servers.reeve.bearer_token_env_var=\"REEVE_MCP_TOKEN\"\n-c\nmcp_servers.reeve.tool_timeout_sec=1900\n--\nsecond turn\n"
	if args != want {
		t.Fatalf("unexpected Codex resume arguments:\n%s", args)
	}
}

func TestClaudeScopedMCPPermissions(t *testing.T) {
	for _, role := range []string{store.RoleOrchestrator, store.RoleWorker} {
		t.Run(role, func(t *testing.T) {
			args := captureAgentArguments(t, func(cfg config.AgentConfig) AgentAdapter { return NewClaude(cfg) }, RunRequest{
				Role:             role,
				ResumeExternalID: "claude-native-session",
				Model:            "custom-model",
				SafetyTier:       config.SafetyReadOnly,
				MCPURL:           "http://127.0.0.1/mcp/test",
				Prompt:           "second turn",
			})
			for _, want := range []string{"--resume\nclaude-native-session\n--model\ncustom-model", "mcp__reeve__model_list", "mcp__reeve__model_complete"} {
				if !strings.Contains(args, want) {
					t.Fatalf("missing %q in Claude arguments:\n%s", want, args)
				}
			}
			for _, deny := range []string{"mcp__reeve__*", "mcp__reeve__workspace_merge", "--dangerously-skip-permissions"} {
				if strings.Contains(args, deny) {
					t.Fatalf("unexpected broad permission %q in Claude arguments:\n%s", deny, args)
				}
			}
			if role == store.RoleOrchestrator {
				if !strings.Contains(args, "--permission-mode\ndontAsk\n--tools\nRead,Glob,Grep,ToolSearch") || !strings.Contains(args, "mcp__reeve__fleet_delegate") {
					t.Fatalf("orchestrator should use read-only built-ins and be able to delegate:\n%s", args)
				}
			} else if !strings.Contains(args, "--permission-mode\nplan") || strings.Contains(args, "mcp__reeve__fleet_") {
				t.Fatalf("worker should retain plan mode without fleet permissions:\n%s", args)
			}
		})
	}
}

// TestClaudeMergeToolFollowsApproval checks that the Claude orchestrator may
// call workspace_merge only when the merge would be queued for the user's
// approval, and that a worker never may.
func TestClaudeMergeToolFollowsApproval(t *testing.T) {
	const mergeTool = "mcp__reeve__workspace_merge"
	for _, tc := range []struct {
		role               string
		mergeNeedsApproval bool
		want               bool
	}{
		{store.RoleOrchestrator, true, true},
		{store.RoleOrchestrator, false, false},
		{store.RoleWorker, true, false},
		{store.RoleWorker, false, false},
	} {
		args := captureAgentArguments(t, func(cfg config.AgentConfig) AgentAdapter { return NewClaude(cfg) }, RunRequest{
			Role:               tc.role,
			SafetyTier:         config.SafetyReadOnly,
			MCPURL:             "http://127.0.0.1/mcp/test",
			Prompt:             "turn",
			MergeNeedsApproval: tc.mergeNeedsApproval,
		})
		if got := strings.Contains(args, mergeTool); got != tc.want {
			t.Errorf("role %s, merge approval %v: workspace_merge allowed = %v, want %v", tc.role, tc.mergeNeedsApproval, got, tc.want)
		}
	}
}

func captureAgentArguments(t *testing.T, newAdapter func(config.AgentConfig) AgentAdapter, req RunRequest) string {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "agent")
	argsPath := filepath.Join(dir, "args.txt")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$REEVE_TEST_ARGS\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.AgentConfig{Binary: binary, DefaultModel: "configured-default", Env: map[string]string{"REEVE_TEST_ARGS": argsPath}}
	if _, err := newAdapter(cfg).Run(t.Context(), req, nil); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(args)
}

func TestParseRateLimitHint(t *testing.T) {
	now := time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)

	sig := ParseRateLimitHint("Error 429: rate limit exceeded, resets in 2h 15m", now)
	if sig == nil || sig.ResetsAt == nil {
		t.Fatalf("expected parsed relative duration")
	}
	want := now.Add(2*time.Hour + 15*time.Minute)
	if !sig.ResetsAt.Equal(want) {
		t.Fatalf("expected %v, got %v", want, *sig.ResetsAt)
	}

	sig2 := ParseRateLimitHint("Quota exceeded until 2026-12-17T18:30:00Z", now)
	if sig2 == nil || sig2.ResetsAt == nil {
		t.Fatalf("expected parsed RFC3339 timestamp")
	}
	if sig2.ResetsAt.Hour() != 18 || sig2.ResetsAt.Minute() != 30 {
		t.Fatalf("unexpected timestamp: %v", *sig2.ResetsAt)
	}
}

func TestClaudeAndCodexAndAgyJSONLParsers(t *testing.T) {
	// Claude stream-json
	cl := NewClaude(config.AgentConfig{Pool: "claude-sub"})
	var clRes RunResult
	var clBuf strings.Builder
	cl.parseLine(`{"type":"assistant","session_id":"cl-sess-1","message":{"content":[{"type":"text","text":"Working on it."}]}}`, &clRes, &clBuf, nil)
	cl.parseLine(`{"type":"result","session_id":"cl-sess-1","result":"Done!","usage":{"input_tokens":500,"output_tokens":120,"cache_read_input_tokens":300}}`, &clRes, &clBuf, nil)
	if clRes.ExternalID != "cl-sess-1" || clRes.FinalOutput != "Done!" || clRes.Usage.InputTokens != 500 || clRes.Usage.CacheReadTokens != 300 {
		t.Fatalf("unexpected claude parse result: %+v", clRes)
	}

	// Codex jsonl including rate_limits
	cx := NewCodex(config.AgentConfig{Pool: "codex-sub"})
	var cxRes RunResult
	var cxBuf strings.Builder
	cx.parseLine(`{"type":"thread.started","thread_id":"thr-42"}`, &cxRes, &cxBuf, nil)
	cx.parseLine(`{"type":"item.completed","item":{"type":"agent_message","text":"Tests pass."}}`, &cxRes, &cxBuf, nil)
	cx.parseLine(`{"type":"turn.completed","usage":{"input_tokens":800,"output_tokens":200,"cached_input_tokens":100},"rate_limits":{"primary":{"used_percent":35.5,"resets_at":1797530000}}}`, &cxRes, &cxBuf, nil)
	if cxRes.ExternalID != "thr-42" || cxRes.FinalOutput != "Tests pass." || cxRes.Usage.InputTokens != 800 || len(cxRes.RateLimits) != 1 {
		t.Fatalf("unexpected codex parse result: %+v", cxRes)
	}
	if *cxRes.RateLimits[0].UtilizationPct != 35.5 || cxRes.RateLimits[0].WindowKind != "5h" {
		t.Fatalf("unexpected codex rate limit: %+v", cxRes.RateLimits[0])
	}

	// Antigravity stream-json (v1.6.0 NDJSON envelope)
	ag := NewAntigravity(config.AgentConfig{Pool: "agy-sub"})
	var agRes RunResult
	var agBuf strings.Builder
	var agState agyStreamState
	ag.parseLine(`{"event":"init","conversation_id":"agy-uuid-9"}`, &agRes, &agBuf, &agState, nil)
	ag.parseLine(`{"event":"step_update","step_update":{"conversation_id":"agy-uuid-9","step_type":"agent_response","text_delta":"Refactored handler."}}`, &agRes, &agBuf, &agState, nil)
	ag.parseLine(`{"event":"result","result":{"conversation_id":"agy-uuid-9","status":"SUCCESS","response":"Refactored handler.\n","usage":{"input_tokens":1000,"output_tokens":150,"thinking_tokens":400,"cache_read_tokens":250}}}`, &agRes, &agBuf, &agState, nil)
	if agRes.ExternalID != "agy-uuid-9" || agRes.FinalOutput != "Refactored handler." || agRes.Usage.ThinkingTokens != 400 || agRes.Usage.InputTokens != 1000 {
		t.Fatalf("unexpected agy parse result: %+v", agRes)
	}
}

func TestSplitMCPURLKeepsTokenOutOfURL(t *testing.T) {
	base, tok := splitMCPURL("http://127.0.0.1:7420/mcp/tok_abc")
	if base != "http://127.0.0.1:7420/mcp/" || tok != "tok_abc" {
		t.Fatalf("unexpected split: %q %q", base, tok)
	}
	base, tok = splitMCPURL("http://127.0.0.1:7420/other")
	if base != "http://127.0.0.1:7420/other" || tok != "" {
		t.Fatalf("unexpected split for non-mcp URL: %q %q", base, tok)
	}
}

func TestClaudeMCPIdleTimeoutRaised(t *testing.T) {
	env := claudeEnv(nil, nil, true)
	if env["CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT"] != "1900000" {
		t.Fatalf("env = %v, want the idle timeout raised to 1,900,000 ms", env)
	}
	env = claudeEnv(map[string]string{"CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT": "5"}, map[string]string{"X": "1"}, true)
	if env["CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT"] != "5" || env["X"] != "1" {
		t.Fatalf("user-configured value overwritten: %v", env)
	}
	if env := claudeEnv(nil, nil, false); env != nil {
		t.Fatalf("env set without an MCP server: %v", env)
	}
	// A value exported in the daemon's own environment is the user's too.
	t.Setenv("CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT", "7")
	if env := claudeEnv(nil, nil, true); env["CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT"] != "" {
		t.Fatalf("value from the daemon environment would be overwritten: %v", env)
	}
}

func TestAntigravityMCPEntryRaisesToolTimeout(t *testing.T) {
	dir := t.TempDir()
	cleanup, err := injectAntigravityMCP(t.Context(), dir, "http://localhost/mcp/tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cleanup() }()
	raw, err := os.ReadFile(filepath.Join(dir, ".agents", agyConfigName))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		MCPServers map[string]struct {
			ServerURL      string `json:"serverUrl"`
			TimeoutSeconds int    `json:"timeoutSeconds"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.MCPServers["reeve"]; got.ServerURL != "http://localhost/mcp/tok" || got.TimeoutSeconds != 1900 {
		t.Fatalf("reeve entry = %+v", got)
	}
}

func TestRunJSONLCommandDrainsLargeStderr(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stderrText, err := runJSONLCommand(ctx, "sh", []string{"-c", "head -c 524288 /dev/zero | tr '\\0' x >&2; echo done"}, t.TempDir(), nil, nil, nil)
	if err != nil {
		t.Fatalf("runJSONLCommand failed: %v", err)
	}
	if len(stderrText) != 256*1024 {
		t.Fatalf("expected stderr capped at 256 KiB, got %d", len(stderrText))
	}
}

func TestParseRateLimitHintEdgeCases(t *testing.T) {
	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)

	// Log prefix timestamp should not shadow a later future reset timestamp.
	sig := ParseRateLimitHint("2026-12-18T19:59:00Z ERROR 429 rate limit exceeded, resets at 2026-12-18T21:30:00Z", now)
	if sig == nil || sig.ResetsAt == nil || !sig.ResetsAt.Equal(time.Date(2026, 12, 18, 21, 30, 0, 0, time.UTC)) {
		t.Fatalf("expected 21:30 reset hint, got %+v", sig)
	}

	// Leading "wait a moment" should not shadow "resets in 5m".
	sig = ParseRateLimitHint("quota exceeded; wait a moment, resets in 5m", now)
	if sig == nil || sig.ResetsAt == nil || !sig.ResetsAt.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("expected 5m reset hint, got %+v", sig)
	}

	// Overflowing durations should be ignored.
	if sig := ParseRateLimitHint("rate limit exceeded, resets in 999999999999999999h", now); sig != nil {
		t.Fatalf("expected nil for overflowing duration, got %+v", sig)
	}
}
