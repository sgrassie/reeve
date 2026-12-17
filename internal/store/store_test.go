package store

import (
	"context"
	"errors"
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
		Branch:     "mousagetes/feature",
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
