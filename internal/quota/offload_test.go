package quota

import (
	"context"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/store"
)

func TestOffload(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := NewEngine(st)
	if err := e.SyncConfigPools(ctx, config.Default()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	empty, err := e.Offload(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if empty.LocalSharePct != nil || empty.LocalTokens != 0 {
		t.Fatalf("no usage should give a nil share: %+v", empty)
	}
	for _, u := range []store.UsageEvent{
		{PoolID: "local-llama", InputTokens: 1000, OutputTokens: 200, ThinkingTokens: 100, CreatedAt: now.Add(-time.Hour)},
		{PoolID: "claude-sub", InputTokens: 50, OutputTokens: 600, ThinkingTokens: 100, CacheReadTokens: 9000, CreatedAt: now.Add(-time.Hour)},
		{PoolID: "local-llama", InputTokens: 7000, OutputTokens: 7000, CreatedAt: now.Add(-48 * time.Hour)},
	} {
		if err := e.RecordUsage(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	day, err := e.Offload(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if day.LocalTokens != 1300 || day.LocalGenerated != 300 || day.PaidGenerated != 700 {
		t.Fatalf("24h offload = %+v", day)
	}
	if day.LocalSharePct == nil || *day.LocalSharePct != 30 {
		t.Fatalf("24h share = %v, want 30", day.LocalSharePct)
	}
	week, err := e.Offload(ctx, now.Add(-7*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if week.LocalTokens != 15300 || week.LocalGenerated != 7300 {
		t.Fatalf("7d offload = %+v", week)
	}
}

func TestFormatOffloadLine(t *testing.T) {
	pct := func(v float64) *float64 { return &v }
	day := OffloadSummary{LocalSharePct: pct(41.4)}
	week := OffloadSummary{LocalSharePct: pct(36.6), LocalTokens: 1_240_000}
	want := "Local offload: 41% of generated tokens (24h), 37% (7d); 1.2M tokens handled locally (7d)"
	if got := FormatOffloadLine(day, week); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if got := FormatOffloadLine(OffloadSummary{}, OffloadSummary{LocalTokens: 900}); got != "Local offload: no tokens generated (24h), no tokens generated (7d); 900 tokens handled locally (7d)" {
		t.Fatalf("empty windows: %q", got)
	}
}
