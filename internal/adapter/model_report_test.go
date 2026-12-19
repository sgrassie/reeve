package adapter

import (
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/config"
)

func TestClaudeReportsResolvedModelFromInitEvent(t *testing.T) {
	cl := NewClaude(config.AgentConfig{Pool: "claude-sub"})
	var res RunResult
	var buf strings.Builder
	var got []StreamEvent
	emit := func(ev StreamEvent) { got = append(got, ev) }

	cl.parseLine(`{"type":"system","subtype":"init","session_id":"s1","model":"claude-sonnet-5-5","tools":[]}`, &res, &buf, emit)

	if res.Model != "claude-sonnet-5-5" {
		t.Fatalf("result model = %q", res.Model)
	}
	if len(got) != 1 || got[0].Kind != "model" || got[0].Model != "claude-sonnet-5-5" {
		t.Fatalf("emitted %+v", got)
	}
}

func TestClaudeIgnoresInitEventWithoutModel(t *testing.T) {
	cl := NewClaude(config.AgentConfig{Pool: "claude-sub"})
	var res RunResult
	var buf strings.Builder
	var got []StreamEvent

	cl.parseLine(`{"type":"system","subtype":"init","session_id":"s1"}`, &res, &buf, func(ev StreamEvent) { got = append(got, ev) })

	if res.Model != "" || len(got) != 0 {
		t.Fatalf("result %+v, emitted %+v", res, got)
	}
}
