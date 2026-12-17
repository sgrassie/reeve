package store

import (
	"context"
	"fmt"
	"time"
)

// PruneStats reports how many rows a retention pass removed.
type PruneStats struct {
	RunEvents      int64
	UsageEvents    int64
	QuotaSnapshots int64
}

// PruneBefore deletes append-only telemetry older than cutoff: run events,
// usage events and quota snapshots. The most recent quota snapshot for each
// pool and window is always kept so reset timers survive the pass.
func (s *Store) PruneBefore(ctx context.Context, cutoff time.Time) (PruneStats, error) {
	var stats PruneStats
	c := formatTime(cutoff)
	res, err := s.db.ExecContext(ctx, `DELETE FROM run_events WHERE created_at < ?`, c)
	if err != nil {
		return stats, fmt.Errorf("prune run events: %w", err)
	}
	stats.RunEvents, _ = res.RowsAffected()

	res, err = s.db.ExecContext(ctx, `DELETE FROM usage_events WHERE created_at < ?`, c)
	if err != nil {
		return stats, fmt.Errorf("prune usage events: %w", err)
	}
	stats.UsageEvents, _ = res.RowsAffected()

	res, err = s.db.ExecContext(ctx,
		`DELETE FROM quota_snapshots
		 WHERE observed_at < ?
		   AND id NOT IN (SELECT MAX(id) FROM quota_snapshots GROUP BY pool_id, window_kind)`, c)
	if err != nil {
		return stats, fmt.Errorf("prune quota snapshots: %w", err)
	}
	stats.QuotaSnapshots, _ = res.RowsAffected()
	return stats, nil
}

// MaxRunEventSeq returns the highest persisted event sequence number for a run (0 if none).
func (s *Store) MaxRunEventSeq(ctx context.Context, runID string) (int, error) {
	var seq int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM run_events WHERE run_id = ?`, runID).Scan(&seq); err != nil {
		return 0, fmt.Errorf("max run event seq: %w", err)
	}
	return seq, nil
}
