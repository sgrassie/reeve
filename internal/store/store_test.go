package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreMemoryFTSAndPromotion(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	proj, err := s.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	if err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}

	draft, err := s.PutMemory(ctx, &MemoryEntry{
		ProjectID:   proj.ID,
		TopicKey:    "arch/jwt-rotation",
		Kind:        MemoryKindDecision,
		Status:      MemoryStatusDraft,
		Content:     "Rotate signing keys every 24h using JWKS endpoint",
		Tags:        []string{"auth", "security"},
		AuthorAgent: "codex",
	})
	if err != nil {
		t.Fatalf("PutMemory: %v", err)
	}

	brief, err := s.ProjectBrief(ctx, proj.ID, 4096)
	if err != nil {
		t.Fatalf("ProjectBrief: %v", err)
	}
	if brief != "" {
		t.Fatalf("expected empty brief before promotion, got %q", brief)
	}

	if _, err := s.PromoteMemory(ctx, draft.ID, MemoryStatusCanonical); err != nil {
		t.Fatalf("PromoteMemory: %v", err)
	}

	hits, err := s.SearchMemory(ctx, proj.ID, "JWKS rotation", "", "", 5)
	if err != nil {
		t.Fatalf("SearchMemory: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != draft.ID {
		t.Fatalf("expected 1 hit matching %s, got %d", draft.ID, len(hits))
	}

	brief, err = s.ProjectBrief(ctx, proj.ID, 4096)
	if err != nil {
		t.Fatalf("ProjectBrief: %v", err)
	}
	if !strings.Contains(brief, "arch/jwt-rotation") {
		t.Fatalf("expected promoted memory in brief, got %q", brief)
	}
}

func TestStoreWorkspaceLocking(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	proj, _ := s.UpsertProject(ctx, "demo", "/tmp/demo", "main", "claude")
	ws, err := s.CreateWorkspace(ctx, &Workspace{
		ProjectID:  proj.ID,
		Name:       "wt/feature",
		Path:       "/tmp/demo-wt",
		Branch:     "reeve/feature",
		BaseCommit: "abc123",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	if err := s.AcquireWorkspaceLock(ctx, ws.ID, "run_1"); err != nil {
		t.Fatalf("AcquireWorkspaceLock run_1: %v", err)
	}
	if err := s.AcquireWorkspaceLock(ctx, ws.ID, "run_2"); !errors.Is(err, ErrWorkspaceLock) {
		t.Fatalf("expected ErrWorkspaceLock for run_2, got %v", err)
	}
	if err := s.ReleaseWorkspaceLock(ctx, ws.ID, "run_1"); err != nil {
		t.Fatalf("ReleaseWorkspaceLock: %v", err)
	}
	if err := s.AcquireWorkspaceLock(ctx, ws.ID, "run_2"); err != nil {
		t.Fatalf("AcquireWorkspaceLock run_2 after release: %v", err)
	}
}

func TestStoreQuotaUsageAndSnapshots(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	if err := s.UpsertQuotaPool(ctx, QuotaPool{
		ID:          "claude-sub",
		DisplayName: "Claude Subscription",
		Provider:    "anthropic",
		PlanType:    "sub_5h_7d",
	}); err != nil {
		t.Fatalf("UpsertQuotaPool: %v", err)
	}

	now := time.Now().UTC()
	_ = s.RecordUsage(ctx, UsageEvent{
		PoolID:       "claude-sub",
		AgentID:      "claude",
		InputTokens:  1000,
		OutputTokens: 250,
		CreatedAt:    now.Add(-6 * time.Hour), // outside 5h window
	})
	_ = s.RecordUsage(ctx, UsageEvent{
		PoolID:       "claude-sub",
		AgentID:      "opencode",
		InputTokens:  2000,
		OutputTokens: 500,
		CreatedAt:    now.Add(-1 * time.Hour), // inside 5h window
	})

	totals5h, err := s.SumUsageSince(ctx, "claude-sub", now.Add(-5*time.Hour))
	if err != nil {
		t.Fatalf("SumUsageSince: %v", err)
	}
	if totals5h.TotalTokens != 2500 || totals5h.EventCount != 1 {
		t.Fatalf("expected 2500 tokens / 1 event in 5h window, got %+v", totals5h)
	}

	pct := 42.5
	reset := now.Add(3 * time.Hour)
	if err := s.RecordQuotaSnapshot(ctx, QuotaSnapshot{
		PoolID:         "claude-sub",
		WindowKind:     "5h",
		UtilizationPct: &pct,
		ResetsAt:       &reset,
		Source:         "rate_limit_snapped",
	}); err != nil {
		t.Fatalf("RecordQuotaSnapshot: %v", err)
	}

	snaps, err := s.LatestQuotaSnapshots(ctx, "claude-sub")
	if err != nil {
		t.Fatalf("LatestQuotaSnapshots: %v", err)
	}
	if snaps["5h"].UtilizationPct == nil || *snaps["5h"].UtilizationPct != 42.5 {
		t.Fatalf("unexpected snapshot: %+v", snaps["5h"])
	}
}

func TestPruneBeforeKeepsLatestQuotaSnapshot(t *testing.T) {
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.db.ExecContext(ctx, `INSERT INTO quota_pools (id, display_name, provider, plan_type) VALUES ('p', 'P', 'x', 'sub_5h_7d')`); err != nil {
		t.Fatal(err)
	}
	old := formatTime(time.Now().Add(-60 * 24 * time.Hour))
	for i := 0; i < 3; i++ {
		if _, err := st.db.ExecContext(ctx, `INSERT INTO quota_snapshots (pool_id, window_kind, source, observed_at) VALUES ('p', '5h', 'manual', ?)`, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.ExecContext(ctx, `INSERT INTO usage_events (pool_id, agent_id, created_at) VALUES ('p', 'a', ?)`, old); err != nil {
		t.Fatal(err)
	}
	stats, err := st.PruneBefore(ctx, time.Now().Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if stats.QuotaSnapshots != 2 || stats.UsageEvents != 1 {
		t.Fatalf("unexpected prune stats %+v", stats)
	}
	var n int
	_ = st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM quota_snapshots`).Scan(&n)
	if n != 1 {
		t.Fatalf("expected latest snapshot kept, have %d", n)
	}
}

func TestStoreSettingsAndLastActiveProject(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	ctx := context.Background()
	if _, err := s.GetSetting(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing setting, got %v", err)
	}
	if id, err := s.GetLastActiveProjectID(ctx); err != nil || id != "" {
		t.Fatalf("expected empty last active project ID initially, got %q (err=%v)", id, err)
	}

	p1, err := s.UpsertProject(ctx, "alpha", "/tmp/alpha", "main", "claude")
	if err != nil {
		t.Fatalf("UpsertProject alpha: %v", err)
	}
	p2, err := s.UpsertProject(ctx, "beta", "/tmp/beta", "main", "claude")
	if err != nil {
		t.Fatalf("UpsertProject beta: %v", err)
	}

	if err := s.SetLastActiveProjectID(ctx, p1.ID); err != nil {
		t.Fatalf("SetLastActiveProjectID p1: %v", err)
	}
	if id, err := s.GetLastActiveProjectID(ctx); err != nil || id != p1.ID {
		t.Fatalf("expected %q, got %q (err=%v)", p1.ID, id, err)
	}

	// Overwrite with p2 and verify persistence across reopen.
	if err := s.SetLastActiveProjectID(ctx, p2.ID); err != nil {
		t.Fatalf("SetLastActiveProjectID p2: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()

	if id, err := s2.GetLastActiveProjectID(ctx); err != nil || id != p2.ID {
		t.Fatalf("expected persisted %q after reopen, got %q (err=%v)", p2.ID, id, err)
	}
}

func TestOpenRelativePath(t *testing.T) {
	t.Chdir(t.TempDir())
	s, err := Open(filepath.Join("data", "reeve.db"))
	if err != nil {
		t.Fatalf("Open with a relative path: %v", err)
	}
	defer s.Close()
	if _, err := s.UpsertProject(context.Background(), "demo", "/tmp/demo", "main", "claude"); err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
}

func TestListActiveRuns(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	proj, _ := st.UpsertProject(ctx, "demo", t.TempDir(), "main", "claude")
	ws, _ := st.CreateWorkspace(ctx, &Workspace{ProjectID: proj.ID, Name: "main", Path: t.TempDir(), Branch: "main", IsMain: true})
	sess, _ := st.CreateSession(ctx, proj.ID, "s", "claude", "")
	running, _ := st.CreateRun(ctx, &Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "claude", Role: RoleOrchestrator, Status: RunRunning})
	queued, _ := st.CreateRun(ctx, &Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "codex", Role: RoleWorker, Status: RunQueued})
	_, _ = st.CreateRun(ctx, &Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "codex", Role: RoleWorker, Status: RunCompleted})

	runs, err := st.ListActiveRuns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range runs {
		got[r.ID] = true
	}
	if len(runs) != 2 || !got[running.ID] || !got[queued.ID] {
		t.Fatalf("active runs = %+v", runs)
	}
}

func TestIsTerminalRunStatus(t *testing.T) {
	for status, want := range map[string]bool{
		RunQueued: false, RunRunning: false, RunCompleted: true, RunFailed: true, RunCancelled: true,
	} {
		if got := IsTerminalRunStatus(status); got != want {
			t.Errorf("IsTerminalRunStatus(%q) = %v", status, got)
		}
	}
}

func TestSetRunModelIfEmpty(t *testing.T) {
	ctx := t.Context()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	proj, err := st.UpsertProject(ctx, "demo", t.TempDir(), "main", "claude")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, &Workspace{ProjectID: proj.ID, Name: "main", Path: t.TempDir(), Branch: "main", IsMain: true})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := st.CreateSession(ctx, proj.ID, "s", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	blank, _ := st.CreateRun(ctx, &Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "claude", Role: RoleWorker})
	chosen, _ := st.CreateRun(ctx, &Run{SessionID: sess.ID, WorkspaceID: ws.ID, AgentID: "claude", Model: "opus", Role: RoleWorker})

	for _, id := range []string{blank.ID, chosen.ID} {
		if err := st.SetRunModelIfEmpty(ctx, id, "claude-sonnet-5-5"); err != nil {
			t.Fatal(err)
		}
	}
	if r, _ := st.GetRun(ctx, blank.ID); r.Model != "claude-sonnet-5-5" {
		t.Fatalf("blank run model = %q", r.Model)
	}
	if r, _ := st.GetRun(ctx, chosen.ID); r.Model != "opus" {
		t.Fatalf("chosen run model = %q", r.Model)
	}
}
