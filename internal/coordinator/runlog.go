package coordinator

import (
	"context"
	"log/slog"

	"github.com/stuart/reeve/internal/events"
)

// StartRunLog writes run status changes, tool calls and errors to the daemon
// log until ctx ends. Interactive front ends that share the terminal should
// not call it.
func (c *Coordinator) StartRunLog(ctx context.Context) {
	events.LogRuns(ctx, c.bus, slog.Default())
}
