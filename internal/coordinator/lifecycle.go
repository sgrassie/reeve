package coordinator

import (
	"context"
	"log/slog"
	"os"
	"syscall"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/store"
)

// Shutdown cancels every live run and waits for them to finish, bounded by ctx.
// Returns ctx.Err() if runs are still live at the deadline. Safe to call twice.
//
// Once Shutdown has begun, new runs are still recorded but start with an
// already-cancelled context, so they finish as cancelled without invoking
// their agent.
func (c *Coordinator) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	c.shuttingDown = true
	c.mu.Unlock()
	c.baseCancel()
	c.modelDiscoveryMu.Lock()
	c.modelDiscoveryClosed = true
	c.modelDiscoveryMu.Unlock()

	done := make(chan struct{})
	go func() {
		c.runs.Wait()
		c.discoveries.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RecoveryStats counts what RecoverInterrupted repaired.
type RecoveryStats struct {
	ProcessesKilled, WorkspacesUnlocked, RunsFailed, SessionsReset, MergesReset int
}

// RecoverInterrupted repairs state left by a daemon that stopped without
// cleaning up. Call once, before serving, and only from the daemon that holds
// the database lock (store.AcquireDaemonLock).
// Every step logs failures and carries on.
func (c *Coordinator) RecoverInterrupted(ctx context.Context) RecoveryStats {
	var stats RecoveryStats
	st := c.store

	procs, err := st.ListRunProcesses(ctx)
	if err != nil {
		slog.Warn("recovery: list run processes", "err", err)
	}
	stillAlive := make(map[string]bool)
	for _, p := range procs {
		// Only signal a process whose start time matches the recorded one, so
		// a recycled pid is never touched.
		psCtx, psCancel := context.WithTimeout(ctx, 2*time.Second)
		started, err := adapter.ProcessStartTime(psCtx, p.PID)
		psCancel()
		if err != nil || started != p.StartedAt {
			if p.PID > 1 && syscall.Kill(p.PID, 0) == nil {
				slog.Warn("recovery: possible leftover agent process not terminated because its identity could not be confirmed",
					"run", p.RunID, "pid", p.PID)
			}
			continue
		}
		if err := adapter.TerminateGroup(p.PID, 2*time.Second); err != nil {
			slog.Warn("recovery: terminate agent process", "run", p.RunID, "pid", p.PID, "err", err)
			stillAlive[p.RunID] = true
			continue
		}
		stats.ProcessesKilled++
	}

	locked, err := st.ListLockedWorkspaces(ctx)
	if err != nil {
		slog.Warn("recovery: list locked workspaces", "err", err)
	}
	for _, ws := range locked {
		if stillAlive[ws.LockRunID] {
			slog.Warn("recovery: keeping workspace locked because owning process could not be terminated",
				"workspace", ws.ID, "run", ws.LockRunID)
			continue
		}
		if !ws.IsMain {
			if _, statErr := os.Stat(ws.Path); statErr == nil {
				if _, err := c.git.Checkpoint(ctx, ws, ws.LockRunID, "recovered after daemon restart"); err != nil {
					slog.Warn("recovery: checkpoint workspace", "workspace", ws.ID, "err", err)
				}
			}
		}
		if err := st.ForceReleaseWorkspaceLock(ctx, ws.ID); err != nil {
			slog.Warn("recovery: release workspace lock", "workspace", ws.ID, "err", err)
			continue
		}
		stats.WorkspacesUnlocked++
	}

	if n, err := st.FailInterruptedRuns(ctx, store.InterruptedByDaemonRestart); err != nil {
		slog.Warn("recovery: fail interrupted runs", "err", err)
	} else {
		stats.RunsFailed = int(n)
	}
	if n, err := st.ResetRunningSessions(ctx); err != nil {
		slog.Warn("recovery: reset running sessions", "err", err)
	} else {
		stats.SessionsReset = int(n)
	}
	if n, err := st.ResetClaimedMerges(ctx); err != nil {
		slog.Warn("recovery: reset claimed merges", "err", err)
	} else {
		stats.MergesReset = int(n)
	}
	for _, p := range procs {
		if stillAlive[p.RunID] {
			continue
		}
		if err := st.DeleteRunProcess(ctx, p.RunID); err != nil {
			slog.Warn("recovery: delete run process record", "run", p.RunID, "err", err)
		}
	}

	if stats != (RecoveryStats{}) {
		slog.Info("recovered interrupted state",
			"processes_killed", stats.ProcessesKilled,
			"workspaces_unlocked", stats.WorkspacesUnlocked,
			"runs_failed", stats.RunsFailed,
			"sessions_reset", stats.SessionsReset,
			"merges_reset", stats.MergesReset)
	}
	return stats
}
