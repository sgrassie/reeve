package quota

import (
	"context"
	"fmt"
	"time"

	"github.com/stuart/reeve/internal/config"
)

// OffloadSummary says how much work the free local pools took over a window.
//
// The share is of generated tokens (output plus thinking), because input
// counts are not comparable across pools: subscription CLIs report most of
// their context as cache reads, while a local agent loop reports its whole
// context on every step. LocalTokens (input, output and thinking) is an
// absolute figure and plays no part in the share.
type OffloadSummary struct {
	LocalTokens    int64 `json:"local_tokens"`
	LocalGenerated int64 `json:"local_generated"`
	PaidGenerated  int64 `json:"paid_generated"`
	// LocalSharePct is nil when nothing was generated in the window.
	LocalSharePct *float64 `json:"local_share_pct"`
}

// Offload summarises usage since a time, split between local-plan pools and
// every other pool.
func (e *Engine) Offload(ctx context.Context, since time.Time) (OffloadSummary, error) {
	byPlan, err := e.store.SumUsageByPlanSince(ctx, since)
	if err != nil {
		return OffloadSummary{}, err
	}
	var out OffloadSummary
	for plan, u := range byPlan {
		generated := u.OutputTokens + u.ThinkingTokens
		if plan == config.PlanLocal {
			out.LocalTokens += u.InputTokens + generated
			out.LocalGenerated += generated
		} else {
			out.PaidGenerated += generated
		}
	}
	if total := out.LocalGenerated + out.PaidGenerated; total > 0 {
		pct := float64(out.LocalGenerated) / float64(total) * 100
		out.LocalSharePct = &pct
	}
	return out, nil
}

// OffloadWindows returns the offload summary for the last 24 hours and 7 days,
// keyed "24h" and "7d".
func (e *Engine) OffloadWindows(ctx context.Context) (map[string]OffloadSummary, error) {
	now := time.Now().UTC()
	out := make(map[string]OffloadSummary, 2)
	for kind, dur := range map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour} {
		summary, err := e.Offload(ctx, now.Add(-dur))
		if err != nil {
			return nil, err
		}
		out[kind] = summary
	}
	return out, nil
}

// FormatOffloadLine renders the one-line readout shown by `reeve quota`.
func FormatOffloadLine(day, week OffloadSummary) string {
	share := func(s OffloadSummary, first bool) string {
		if s.LocalSharePct == nil {
			return "no tokens generated"
		}
		if first {
			return fmt.Sprintf("%.0f%% of generated tokens", *s.LocalSharePct)
		}
		return fmt.Sprintf("%.0f%%", *s.LocalSharePct)
	}
	return fmt.Sprintf("Local offload: %s (24h), %s (7d); %s tokens handled locally (7d)",
		share(day, true), share(week, false), compactTokens(week.LocalTokens))
}

func compactTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}
