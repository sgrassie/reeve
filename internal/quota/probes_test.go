package quota

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stuart/mousagetes/internal/config"
	"github.com/stuart/mousagetes/internal/store"
)

type stubModelProber struct {
	called []string
}

func (s *stubModelProber) ProbeLlamaServer(_ context.Context, alias string) (map[string]any, error) {
	s.called = append(s.called, alias)
	return map[string]any{"active_slots": 0, "total_slots": 1, "n_ctx": 50176}, nil
}

func TestProberCodexClaudeAndLlamaFixtures(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()

	codexDir := filepath.Join(t.TempDir(), "codex")
	claudeDir := filepath.Join(t.TempDir(), "claude")
	_ = os.MkdirAll(filepath.Join(codexDir, "2026", "12"), 0o755)
	_ = os.MkdirAll(filepath.Join(claudeDir, "proj-a"), 0o755)

	reset5h := now.Add(3 * time.Hour).Unix()
	reset7d := now.Add(4 * 24 * time.Hour).Unix()

	codexLog := fmt.Sprintf(
		`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","rate_limits":{"limit_id":"codex","plan_type":"plus","primary":{"used_percent":25.0,"window_minutes":300,"resets_at":%d},"secondary":{"used_percent":61.0,"window_minutes":10080,"resets_at":%d}}}}`+"\n",
		now.Add(-5*time.Minute).Format(time.RFC3339Nano), reset5h, reset7d,
	)
	if err := os.WriteFile(filepath.Join(codexDir, "2026", "12", "session.jsonl"), []byte(codexLog), 0o644); err != nil {
		t.Fatal(err)
	}

	// Include duplicate message ID (must deduplicate) plus an older message inside 7d but outside 5h.
	claudeLog := stringsJoinLines(
		fmt.Sprintf(`{"timestamp":%q,"message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":1000,"output_tokens":200,"cache_read_input_tokens":5000}}}`, now.Add(-30*time.Minute).Format(time.RFC3339Nano)),
		fmt.Sprintf(`{"timestamp":%q,"message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":1000,"output_tokens":200,"cache_read_input_tokens":5000}}}`, now.Add(-30*time.Minute).Format(time.RFC3339Nano)),
		fmt.Sprintf(`{"timestamp":%q,"message":{"id":"msg_2","model":"claude-opus-5-5","usage":{"input_tokens":2000,"output_tokens":300}}}`, now.Add(-24*time.Hour).Format(time.RFC3339Nano)),
	)
	if err := os.WriteFile(filepath.Join(claudeDir, "proj-a", "sess.jsonl"), []byte(claudeLog), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	eng := NewEngine(st)
	if err := eng.SyncConfigPools(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	mp := &stubModelProber{}
	prober := NewProber(cfg, eng, mp).WithDirs(codexDir, claudeDir)
	results := prober.ProbeAll(ctx)
	if len(results) < 3 {
		t.Fatalf("expected at least 3 probe results, got %+v", results)
	}
	if len(mp.called) != 1 || mp.called[0] != "local-llama" {
		t.Fatalf("expected local-llama probe call, got %+v", mp.called)
	}

	summary, err := eng.Summary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]PoolStatus{}
	for _, ps := range summary {
		byID[ps.Pool.ID] = ps
	}

	codex5h := byID["codex-sub"].Windows["5h"]
	if codex5h.Source != SourceCLILive || codex5h.UtilizationPct == nil || *codex5h.UtilizationPct != 25.0 || codex5h.ResetsInSec == nil {
		t.Fatalf("unexpected codex-sub 5h window: %+v", codex5h)
	}
	codex7d := byID["codex-sub"].Windows["7d"]
	if codex7d.UtilizationPct == nil || *codex7d.UtilizationPct != 61.0 {
		t.Fatalf("unexpected codex-sub 7d window: %+v", codex7d)
	}

	claude5h := byID["claude-sub"].Windows["5h"]
	claude7d := byID["claude-sub"].Windows["7d"]
	if claude5h.Usage.TotalTokens != 1200 || claude5h.Source != SourceCLILive {
		t.Fatalf("expected deduplicated 1200 tokens in claude 5h window, got %+v", claude5h)
	}
	if claude7d.Usage.TotalTokens != 3500 {
		t.Fatalf("expected 3500 tokens in claude 7d window, got %+v", claude7d)
	}
}

func stringsJoinLines(lines ...string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}
