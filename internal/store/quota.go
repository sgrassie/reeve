package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

func (s *Store) UpsertQuotaPool(ctx context.Context, p QuotaPool) error {
	if p.ConfigJSON == "" {
		p.ConfigJSON = "{}"
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO quota_pools (id, display_name, provider, plan_type, soft_limit_5h, soft_limit_7d, config_json)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   display_name = excluded.display_name,
		   provider = excluded.provider,
		   plan_type = excluded.plan_type,
		   soft_limit_5h = excluded.soft_limit_5h,
		   soft_limit_7d = excluded.soft_limit_7d,
		   config_json = excluded.config_json`,
		p.ID, p.DisplayName, p.Provider, p.PlanType, p.SoftLimit5h, p.SoftLimit7d, p.ConfigJSON,
	)
	if err != nil {
		return fmt.Errorf("upsert quota pool %q: %w", p.ID, err)
	}
	return nil
}

func (s *Store) ListQuotaPools(ctx context.Context) ([]QuotaPool, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, display_name, provider, plan_type, soft_limit_5h, soft_limit_7d, config_json FROM quota_pools ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list quota pools: %w", err)
	}
	defer rows.Close()
	var out []QuotaPool
	for rows.Next() {
		var p QuotaPool
		if err := rows.Scan(&p.ID, &p.DisplayName, &p.Provider, &p.PlanType, &p.SoftLimit5h, &p.SoftLimit7d, &p.ConfigJSON); err != nil {
			return nil, fmt.Errorf("scan quota pool: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) RecordUsage(ctx context.Context, u UsageEvent) error {
	if u.CreatedAt.IsZero() {
		u.CreatedAt = time.Now().UTC()
	}
	var projID, runID sql.NullString
	if u.ProjectID != "" {
		projID = sql.NullString{String: u.ProjectID, Valid: true}
	}
	if u.RunID != "" {
		runID = sql.NullString{String: u.RunID, Valid: true}
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO usage_events (pool_id, agent_id, model, project_id, run_id, input_tokens, output_tokens, thinking_tokens, cache_read_tokens, cache_write_tokens, duration_ms, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.PoolID, u.AgentID, u.Model, projID, runID, u.InputTokens, u.OutputTokens, u.ThinkingTokens, u.CacheReadTokens, u.CacheWriteTokens, u.DurationMS, formatTime(u.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("record usage: %w", err)
	}
	return nil
}

func (s *Store) SumUsageSince(ctx context.Context, poolID string, since time.Time) (UsageTotals, error) {
	var t UsageTotals
	err := s.db.QueryRowContext(ctx,
		`SELECT
		   COALESCE(SUM(input_tokens), 0),
		   COALESCE(SUM(output_tokens), 0),
		   COALESCE(SUM(thinking_tokens), 0),
		   COALESCE(SUM(cache_read_tokens), 0),
		   COALESCE(SUM(cache_write_tokens), 0),
		   COUNT(*)
		 FROM usage_events
		 WHERE pool_id = ? AND created_at >= ?`,
		poolID, formatTime(since),
	).Scan(&t.InputTokens, &t.OutputTokens, &t.ThinkingTokens, &t.CacheReadTokens, &t.CacheWriteTokens, &t.EventCount)
	if err != nil {
		return t, fmt.Errorf("sum usage: %w", err)
	}
	t.TotalTokens = t.InputTokens + t.OutputTokens + t.ThinkingTokens
	return t, nil
}

// PlanUsage totals usage events for the pools of one plan type.
type PlanUsage struct {
	InputTokens    int64
	OutputTokens   int64
	ThinkingTokens int64
}

// SumUsageByPlanSince totals usage since a time, keyed by the pool's plan
// type. Usage for a pool that no longer exists is keyed by "".
func (s *Store) SumUsageByPlanSince(ctx context.Context, since time.Time) (map[string]PlanUsage, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT COALESCE(p.plan_type, ''),
		   COALESCE(SUM(u.input_tokens), 0), COALESCE(SUM(u.output_tokens), 0), COALESCE(SUM(u.thinking_tokens), 0)
		 FROM usage_events u LEFT JOIN quota_pools p ON p.id = u.pool_id
		 WHERE u.created_at >= ? GROUP BY 1`, formatTime(since))
	if err != nil {
		return nil, fmt.Errorf("sum usage by plan: %w", err)
	}
	defer rows.Close()
	out := make(map[string]PlanUsage)
	for rows.Next() {
		var plan string
		var u PlanUsage
		if err := rows.Scan(&plan, &u.InputTokens, &u.OutputTokens, &u.ThinkingTokens); err != nil {
			return nil, fmt.Errorf("scan usage by plan: %w", err)
		}
		out[plan] = u
	}
	return out, rows.Err()
}

func (s *Store) RecordQuotaSnapshot(ctx context.Context, snap QuotaSnapshot) error {
	if snap.ObservedAt.IsZero() {
		snap.ObservedAt = time.Now().UTC()
	}
	if snap.RawMetaJSON == "" {
		snap.RawMetaJSON = "{}"
	}
	var util sql.NullFloat64
	if snap.UtilizationPct != nil {
		util = sql.NullFloat64{Float64: *snap.UtilizationPct, Valid: true}
	}
	var resets sql.NullString
	if snap.ResetsAt != nil {
		resets = sql.NullString{String: formatTime(*snap.ResetsAt), Valid: true}
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO quota_snapshots (pool_id, window_kind, utilization_pct, resets_at, source, raw_meta_json, observed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		snap.PoolID, snap.WindowKind, util, resets, snap.Source, snap.RawMetaJSON, formatTime(snap.ObservedAt),
	)
	if err != nil {
		return fmt.Errorf("record quota snapshot: %w", err)
	}
	return nil
}

// LatestQuotaSnapshots returns the most recent snapshot per window_kind for a pool,
// ordered by observed_at (falling back to id on ties).
func (s *Store) LatestQuotaSnapshots(ctx context.Context, poolID string) (map[string]QuotaSnapshot, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, pool_id, window_kind, utilization_pct, resets_at, source, raw_meta_json, observed_at
		 FROM (
		     SELECT id, pool_id, window_kind, utilization_pct, resets_at, source, raw_meta_json, observed_at,
		            ROW_NUMBER() OVER (PARTITION BY window_kind ORDER BY observed_at DESC, id DESC) AS rn
		     FROM quota_snapshots
		     WHERE pool_id = ?
		 )
		 WHERE rn = 1`, poolID)
	if err != nil {
		return nil, fmt.Errorf("latest quota snapshots: %w", err)
	}
	defer rows.Close()
	out := make(map[string]QuotaSnapshot)
	for rows.Next() {
		var snap QuotaSnapshot
		var util sql.NullFloat64
		var resets sql.NullString
		var observed string
		if err := rows.Scan(&snap.ID, &snap.PoolID, &snap.WindowKind, &util, &resets, &snap.Source, &snap.RawMetaJSON, &observed); err != nil {
			return nil, fmt.Errorf("scan quota snapshot: %w", err)
		}
		if util.Valid {
			v := util.Float64
			snap.UtilizationPct = &v
		}
		if resets.Valid && resets.String != "" {
			t := parseTime(resets.String)
			snap.ResetsAt = &t
		}
		snap.ObservedAt = parseTime(observed)
		out[snap.WindowKind] = snap
	}
	return out, rows.Err()
}
