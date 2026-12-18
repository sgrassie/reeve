package coordinator

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestOpenCodeRollingUsage(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cli := cfg.Agents["opencode"]
	cli.Binary = filepath.Join(t.TempDir(), "opencode")
	const script = `#!/bin/sh
model=
while [ $# -gt 0 ]; do
	if [ "$1" = --model ]; then model=$2; fi
	shift
done
case "$model" in
	provider/model-a) tokens=10 ;;
	provider/model-b) tokens=20 ;;
	*) exit 2 ;;
esac
printf '{"type":"step_finish","part":{"tokens":{"input":%s,"output":2,"reasoning":1,"cache":{"read":5}}}}\n' "$tokens"
`
	if err := os.WriteFile(cli.Binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	qe := quota.NewEngine(st)
	if err := qe.SyncConfigPools(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	ad := adapter.NewOpenCode(cli)
	coord := New(cfg, st, gitwt.NewManager(st, t.TempDir()), events.NewBus(st), qe, nil, map[string]adapter.AgentAdapter{
		ad.ID(): ad,
	})
	project, session, err := coord.CreateSession(ctx, initRepo(t), "Usage", ad.ID(), "")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := st.GetWorkspaceByName(ctx, project.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"provider/model-a", "provider/model-b"} {
		run, err := st.CreateRun(ctx, &store.Run{
			SessionID: session.ID, WorkspaceID: workspace.ID, AgentID: ad.ID(), Role: store.RoleOrchestrator,
			Model: model, Prompt: "Test", SafetyTier: config.SafetyReadOnly,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := coord.executeRun(ctx, ad, run, workspace, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := qe.RecordUsage(ctx, store.UsageEvent{
		PoolID: ad.Pool(), AgentID: ad.ID(), InputTokens: 500, CreatedAt: time.Now().Add(-25 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	pools, err := qe.Summary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, ps := range pools {
		switch ps.Pool.ID {
		case "opencode-sub":
			found = true
			window := ps.Windows["24h"]
			if len(ps.Windows) != 1 || window.Source != quota.SourceEstimated ||
				window.Usage.TotalTokens != 36 || window.Usage.EventCount != 2 ||
				window.Usage.CacheReadTokens != 10 || window.ResetsAt != nil || window.UtilizationPct != nil {
				t.Errorf("unexpected OpenCode windows: %+v", ps.Windows)
			}
		case "claude-sub":
			if usage := ps.Windows["5h"].Usage.TotalTokens; usage != 0 {
				t.Errorf("OpenCode usage leaked into Claude pool: %d", usage)
			}
		}
	}
	if !found {
		t.Error("OpenCode pool missing")
	}
}
