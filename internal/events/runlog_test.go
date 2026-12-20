package events

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRunLoggerRecordsRunActivity(t *testing.T) {
	var buf bytes.Buffer
	var mu syncBuffer
	mu.buf = &buf
	logger := slog.New(slog.NewTextHandler(&mu, &slog.HandlerOptions{Level: slog.LevelInfo}))
	b := NewBus(nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := LogRuns(ctx, b, logger)

	b.PublishRunEvent(ctx, "sess_1", "run_1", "status", map[string]any{"status": "running", "agent": "opencode", "model": "gpt-6", "role": "worker", "workspace": "wt-a", "parent_run_id": "run_0"})
	b.PublishRunEvent(ctx, "sess_1", "run_1", "tool_call", map[string]any{"tool_name": "bash", "tool_args": `{"command":"cat secrets.env"}`})
	b.PublishRunEvent(ctx, "sess_1", "run_1", "text", map[string]any{"text": "chatter that should not be logged"})
	b.PublishRunEvent(ctx, "sess_1", "run_1", "error", map[string]any{"error": "exit status 1"})
	// A redacted payload arrives as raw JSON rather than a map.
	b.PublishRunEvent(ctx, "sess_1", "run_1", "status", json.RawMessage(`{"status":"failed","agent":"opencode","token":"sk-ant-api03-xxxxxxxxxxxxxxxxxxxxxxxx"}`))

	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(mu.String(), "status=failed") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	out := mu.String()
	for _, want := range []string{
		`msg="run status" run_id=run_1 session_id=sess_1 status=running agent=opencode model=gpt-6 role=worker workspace=wt-a parent_run_id=run_0`,
		`msg="run tool call" run_id=run_1 tool=bash`,
		`level=WARN msg="run error" run_id=run_1 error="exit status 1"`,
		`status=failed`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	for _, banned := range []string{"secrets.env", "chatter", "sk-ant"} {
		if strings.Contains(out, banned) {
			t.Errorf("log leaks %q:\n%s", banned, out)
		}
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf *bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}
