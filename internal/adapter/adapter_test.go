package adapter

import (
	"strings"
	"testing"
	"time"

	"github.com/stuart/mousagetes/internal/config"
)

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
	ag.parseLine(`{"event":"init","conversation_id":"agy-uuid-9"}`, &agRes, &agBuf, nil)
	ag.parseLine(`{"event":"step_update","step_update":{"conversation_id":"agy-uuid-9","step_type":"agent_response","text_delta":"Refactored handler."}}`, &agRes, &agBuf, nil)
	ag.parseLine(`{"event":"result","result":{"conversation_id":"agy-uuid-9","status":"SUCCESS","response":"Refactored handler.\n","usage":{"input_tokens":1000,"output_tokens":150,"thinking_tokens":400,"cache_read_tokens":250}}}`, &agRes, &agBuf, nil)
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
