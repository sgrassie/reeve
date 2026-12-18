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

const pruneBatchSize = 1000

// PruneBefore deletes append-only telemetry older than cutoff in bounded
// batches: run events, usage events and quota snapshots. The most recent quota
// snapshot for each pool and window (by observed_at, then id) is always kept
// so reset timers survive the pass.
func (s *Store) PruneBefore(ctx context.Context, cutoff time.Time) (PruneStats, error) {
	var stats PruneStats
	c := formatTime(cutoff)
	var err error
	if stats.RunEvents, err = s.deleteBatched(ctx,
		`DELETE FROM run_events WHERE id IN (SELECT id FROM run_events WHERE created_at < ? LIMIT ?)`, c); err != nil {
		return stats, fmt.Errorf("prune run events: %w", err)
	}
	if stats.UsageEvents, err = s.deleteBatched(ctx,
		`DELETE FROM usage_events WHERE id IN (SELECT id FROM usage_events WHERE created_at < ? LIMIT ?)`, c); err != nil {
		return stats, fmt.Errorf("prune usage events: %w", err)
	}
	if stats.QuotaSnapshots, err = s.deleteBatched(ctx,
		`DELETE FROM quota_snapshots WHERE id IN (
		     SELECT id FROM quota_snapshots
		     WHERE observed_at < ?
		       AND id NOT IN (
		           SELECT id FROM (
		               SELECT id, ROW_NUMBER() OVER (PARTITION BY pool_id, window_kind ORDER BY observed_at DESC, id DESC) AS rn
		               FROM quota_snapshots
		           ) WHERE rn = 1
		       )
		     LIMIT ?
		 )`, c); err != nil {
		return stats, fmt.Errorf("prune quota snapshots: %w", err)
	}
	return stats, nil
}

func (s *Store) deleteBatched(ctx context.Context, query, cutoff string) (int64, error) {
	var total int64
	for {
		res, err := s.db.ExecContext(ctx, query, cutoff, pruneBatchSize)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < pruneBatchSize {
			return total, nil
		}
	}
}

// MaxRunEventSeq returns the highest persisted event sequence number for a run (0 if none).
func (s *Store) MaxRunEventSeq(ctx context.Context, runID string) (int, error) {
	var seq int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM run_events WHERE run_id = ?`, runID).Scan(&seq); err != nil {
		return 0, fmt.Errorf("max run event seq: %w", err)
	}
	return seq, nil
}
