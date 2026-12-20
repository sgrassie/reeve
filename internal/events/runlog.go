package events

import (
	"context"
	"encoding/json"
	"log/slog"
)

// LogRuns writes a line to the daemon log for each run status change, tool
// call and error, so the log shows what agents are doing. Text, thoughts and
// tool arguments stay out of it: they can hold file contents or secrets.
// It returns a channel that closes once ctx ends and logging has stopped.
func LogRuns(ctx context.Context, b *Bus, log *slog.Logger) <-chan struct{} {
	id, ch := b.Subscribe(512)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer b.Unsubscribe(id)
		for {
			select {
			case <-ctx.Done():
				return
			case env, ok := <-ch:
				if !ok {
					return
				}
				logRunEvent(ctx, log, env)
			}
		}
	}()
	return done
}

func payloadMap(p any) map[string]any {
	switch v := p.(type) {
	case map[string]any:
		return v
	case json.RawMessage:
		var m map[string]any
		_ = json.Unmarshal(v, &m)
		return m
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func logRunEvent(ctx context.Context, log *slog.Logger, env Envelope) {
	switch env.Type {
	case "run.status", "run.tool_call", "run.error", "run.handoff":
	default:
		return
	}
	p := payloadMap(env.Payload)
	switch env.Type {
	case "run.status":
		attrs := []any{"run_id", env.RunID, "session_id", env.SessionID, "status", str(p, "status")}
		for _, key := range []string{"agent", "model", "role", "workspace", "parent_run_id"} {
			if v := str(p, key); v != "" {
				attrs = append(attrs, key, v)
			}
		}
		log.InfoContext(ctx, "run status", attrs...)
	case "run.tool_call":
		log.InfoContext(ctx, "run tool call", "run_id", env.RunID, "tool", str(p, "tool_name"))
	case "run.error":
		msg := str(p, "error")
		if msg == "" {
			msg = str(p, "text")
		}
		log.WarnContext(ctx, "run error", "run_id", env.RunID, "error", msg)
	case "run.handoff":
		log.InfoContext(ctx, "run handoff", "run_id", env.RunID, "workspace", str(p, "workspace"), "to_agent", str(p, "to_agent"))
	}
}
