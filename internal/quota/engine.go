package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

const (
	SourceCLILive          = "cli_live"
	SourceRateLimitSnapped = "rate_limit_snapped"
	SourceManual           = "manual"
	SourceEstimated        = "estimated"
	SourceLocalProbe       = "local_probe"
)

type WindowStatus struct {
	WindowKind        string            `json:"window_kind"`
	Usage             store.UsageTotals `json:"usage"`
	SoftLimit         int64             `json:"soft_limit,omitempty"`
	UtilizationSource string            `json:"-"`
	UtilizationPct    *float64          `json:"utilization_pct,omitempty"`
	ResetsAt          *time.Time        `json:"resets_at,omitempty"`
	ResetsInSec       *int64            `json:"resets_in_sec,omitempty"`
	Source            string            `json:"source"`
	RawMetaJSON       string            `json:"raw_meta_json,omitempty"`
}

type PoolStatus struct {
	Pool    store.QuotaPool         `json:"pool"`
	Windows map[string]WindowStatus `json:"windows"`
}

type Engine struct {
	store *store.Store
}

func NewEngine(st *store.Store) *Engine {
	return &Engine{store: st}
}

// SyncConfigPools persists all pools defined in config.toml into SQLite.
func (e *Engine) SyncConfigPools(ctx context.Context, cfg *config.Config) error {
	for id, pc := range cfg.Pools {
		if err := e.store.UpsertQuotaPool(ctx, store.QuotaPool{
			ID:          id,
			DisplayName: pc.DisplayName,
			Provider:    pc.Provider,
			PlanType:    pc.PlanType,
			SoftLimit5h: pc.SoftLimit5h,
			SoftLimit7d: pc.SoftLimit7d,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) RecordUsage(ctx context.Context, u store.UsageEvent) error {
	return e.store.RecordUsage(ctx, u)
}

func (e *Engine) RecordSnapshot(ctx context.Context, snap store.QuotaSnapshot) error {
	return e.store.RecordQuotaSnapshot(ctx, snap)
}

// CalibrateReset snaps a pool window's reset timer manually or from a parsed rate-limit message.
func (e *Engine) CalibrateReset(ctx context.Context, poolID, windowKind string, resetsAt time.Time, utilizationPct *float64, source string) error {
	if windowKind == "" {
		windowKind = "5h"
	}
	if source == "" {
		source = SourceManual
	}
	return e.store.RecordQuotaSnapshot(ctx, store.QuotaSnapshot{
		PoolID:         poolID,
		WindowKind:     windowKind,
		UtilizationPct: utilizationPct,
		ResetsAt:       &resetsAt,
		Source:         source,
		ObservedAt:     time.Now().UTC(),
	})
}

// Summary computes current rolling usage and reset countdowns for every configured pool.
func (e *Engine) Summary(ctx context.Context) ([]PoolStatus, error) {
	pools, err := e.store.ListQuotaPools(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := make([]PoolStatus, 0, len(pools))

	for _, pool := range pools {
		snaps, err := e.store.LatestQuotaSnapshots(ctx, pool.ID)
		if err != nil {
			return nil, fmt.Errorf("snapshots for %s: %w", pool.ID, err)
		}
		ps := PoolStatus{
			Pool:    pool,
			Windows: make(map[string]WindowStatus),
		}

		switch pool.PlanType {
		case config.PlanSub5h7d:
			w5, err := e.buildRollingWindow(ctx, pool.ID, "5h", 5*time.Hour, pool.SoftLimit5h, snaps["5h"], now)
			if err != nil {
				return nil, err
			}
			w7, err := e.buildRollingWindow(ctx, pool.ID, "7d", 7*24*time.Hour, pool.SoftLimit7d, snaps["7d"], now)
			if err != nil {
				return nil, err
			}
			ps.Windows["5h"] = w5
			ps.Windows["7d"] = w7
		case config.PlanSubShared:
			// Workspace shared-quota plans do not have consumer 5h/7d reset timers.
			usage7d, err := e.store.SumUsageSince(ctx, pool.ID, now.Add(-7*24*time.Hour))
			if err != nil {
				return nil, err
			}
			ws := WindowStatus{
				WindowKind: "shared",
				Usage:      usage7d,
				Source:     SourceEstimated,
			}
			if snap, ok := snaps["shared"]; ok {
				ws.UtilizationPct = snap.UtilizationPct
				ws.UtilizationSource = snap.Source
				ws.Source = snap.Source
				ws.RawMetaJSON = snap.RawMetaJSON
			}
			ps.Windows["shared"] = ws
		case config.PlanLocal:
			usage24h, err := e.store.SumUsageSince(ctx, pool.ID, now.Add(-24*time.Hour))
			if err != nil {
				return nil, err
			}
			ws := WindowStatus{
				WindowKind: "local",
				Usage:      usage24h,
				Source:     SourceLocalProbe,
			}
			if snap, ok := snaps["local"]; ok {
				ws.UtilizationPct = snap.UtilizationPct
				ws.UtilizationSource = snap.Source
				ws.Source = snap.Source
				ws.RawMetaJSON = snap.RawMetaJSON
			}
			ps.Windows["local"] = ws
		default:
			usage24h, err := e.store.SumUsageSince(ctx, pool.ID, now.Add(-24*time.Hour))
			if err != nil {
				return nil, err
			}
			ps.Windows["24h"] = WindowStatus{
				WindowKind: "24h",
				Usage:      usage24h,
				Source:     SourceEstimated,
			}
		}

		out = append(out, ps)
	}
	return out, nil
}

func (e *Engine) buildRollingWindow(ctx context.Context, poolID, kind string, dur time.Duration, softLimit int64, snap store.QuotaSnapshot, now time.Time) (WindowStatus, error) {
	since := now.Add(-dur)
	// If we have an authoritative future reset timestamp, count tokens since the start of that active window.
	if snap.ResetsAt != nil && snap.ResetsAt.After(now) {
		windowStart := snap.ResetsAt.Add(-dur)
		if windowStart.Before(now) {
			since = windowStart
		}
	}
	usage, err := e.store.SumUsageSince(ctx, poolID, since)
	if err != nil {
		return WindowStatus{}, err
	}

	ws := WindowStatus{
		WindowKind: kind,
		Usage:      usage,
		SoftLimit:  softLimit,
		Source:     SourceEstimated,
	}

	if snap.ID != 0 {
		// Only carry forward reset timestamps that are still in the future.
		if snap.ResetsAt != nil && snap.ResetsAt.After(now) {
			r := *snap.ResetsAt
			ws.ResetsAt = &r
			sec := int64(r.Sub(now).Seconds())
			ws.ResetsInSec = &sec
			ws.Source = snap.Source
		}
		// Only carry forward utilization_pct if the observed window has not already reset.
		windowAlreadyReset := snap.ResetsAt != nil && !snap.ResetsAt.After(now)
		fresh := !windowAlreadyReset && snap.ObservedAt.After(now.Add(-dur))
		if fresh && snap.UtilizationPct != nil {
			pct := *snap.UtilizationPct
			ws.UtilizationPct = &pct
			ws.UtilizationSource = snap.Source
			if ws.Source == SourceEstimated {
				ws.Source = snap.Source
			}
		}
		if fresh && snap.RawMetaJSON != "" {
			var meta map[string]any
			if json.Unmarshal([]byte(snap.RawMetaJSON), &meta) == nil {
				key := "cli_tokens_" + kind
				if rawTok, ok := meta[key].(float64); ok && int64(rawTok) > ws.Usage.TotalTokens {
					ws.Usage.TotalTokens = int64(rawTok)
					if ws.Source == SourceEstimated {
						ws.Source = SourceCLILive
					}
				}
			}
		}
		ws.RawMetaJSON = snap.RawMetaJSON
	}

	// Fall back to soft-limit percentage if no authoritative percentage exists.
	if ws.UtilizationPct == nil && softLimit > 0 {
		pct := float64(ws.Usage.TotalTokens) / float64(softLimit) * 100.0
		if pct > 100 {
			pct = 100
		}
		ws.UtilizationPct = &pct
		ws.UtilizationSource = SourceEstimated
	}
	return ws, nil
}
