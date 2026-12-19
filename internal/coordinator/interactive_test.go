package coordinator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/store"
)

func newInteractiveFixture(t *testing.T) (*Coordinator, *store.Workspace) {
	t.Helper()
	coord, proj, _ := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	ws, err := coord.git.CreateWorktree(context.Background(), proj, "wt/hand")
	if err != nil {
		t.Fatal(err)
	}
	return coord, ws
}

func TestInteractiveLeaseLocksAndReleasesTheWorkspace(t *testing.T) {
	ctx := context.Background()
	coord, ws := newInteractiveFixture(t)

	lease, err := coord.BeginInteractive(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(lease.ID, store.InteractiveLeasePrefix) || lease.Path != ws.Path || lease.WorkspaceName != ws.Name {
		t.Fatalf("lease = %+v", lease)
	}
	locked, _ := coord.Store().GetWorkspace(ctx, ws.ID)
	if locked.LockRunID != lease.ID {
		t.Fatalf("lock = %q, want %q", locked.LockRunID, lease.ID)
	}

	// A second interactive session, or a worker, is refused while it is held.
	if _, err := coord.BeginInteractive(ctx, ws.ID); !errors.Is(err, store.ErrWorkspaceLock) {
		t.Fatalf("second begin: %v", err)
	}
	if err := coord.Store().AcquireWorkspaceLock(ctx, ws.ID, "run_worker"); !errors.Is(err, store.ErrWorkspaceLock) {
		t.Fatalf("worker lock: %v", err)
	}

	cp, err := coord.EndInteractive(ctx, ws.ID, lease.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cp != nil {
		t.Fatalf("no changes were made, got checkpoint %+v", cp)
	}
	released, _ := coord.Store().GetWorkspace(ctx, ws.ID)
	if released.LockRunID != "" {
		t.Fatalf("lock still held by %q", released.LockRunID)
	}
}

func TestInteractiveLeaseRefusesAWorkspaceHeldByARun(t *testing.T) {
	ctx := context.Background()
	coord, ws := newInteractiveFixture(t)
	if err := coord.Store().AcquireWorkspaceLock(ctx, ws.ID, "run_worker"); err != nil {
		t.Fatal(err)
	}
	_, err := coord.BeginInteractive(ctx, ws.ID)
	if !errors.Is(err, store.ErrWorkspaceLock) || !strings.Contains(err.Error(), "run_worker") {
		t.Fatalf("err = %v", err)
	}
}

func TestInteractiveLeaseRefusesTheMainCheckout(t *testing.T) {
	ctx := context.Background()
	coord, proj, _ := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	mainWS, err := coord.Store().GetWorkspaceByName(ctx, proj.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.BeginInteractive(ctx, mainWS.ID); err == nil {
		t.Fatal("expected the main checkout to be refused")
	}
}

func TestEndInteractiveCheckpointsChanges(t *testing.T) {
	ctx := context.Background()
	coord, ws := newInteractiveFixture(t)
	lease, err := coord.BeginInteractive(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.Path, "fix.txt"), []byte("by hand\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cp, err := coord.EndInteractive(ctx, ws.ID, lease.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cp == nil || cp.RunID != lease.ID || !strings.Contains(cp.DiffStat, "fix.txt") {
		t.Fatalf("checkpoint = %+v", cp)
	}
	// The handoff packet a later worker gets includes the hand edit.
	packet, err := coord.git.HandoffPacket(ctx, ws, "carry on")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(packet, "fix.txt") {
		t.Fatalf("handoff packet misses the hand edit:\n%s", packet)
	}
}

func TestEndInteractiveRefusesAnotherHoldersLease(t *testing.T) {
	ctx := context.Background()
	coord, ws := newInteractiveFixture(t)
	if err := coord.Store().AcquireWorkspaceLock(ctx, ws.ID, "run_worker"); err != nil {
		t.Fatal(err)
	}
	if _, err := coord.EndInteractive(ctx, ws.ID, store.InteractiveLeasePrefix+"stale"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("err = %v", err)
	}
	held, _ := coord.Store().GetWorkspace(ctx, ws.ID)
	if held.LockRunID != "run_worker" {
		t.Fatalf("worker's lock was released: %q", held.LockRunID)
	}
}
