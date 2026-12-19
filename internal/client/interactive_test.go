package client

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/api"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

func TestInteractiveLeaseOverTheAPI(t *testing.T) {
	ctx := context.Background()
	repoDir := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", "."}, {"commit", "-m", "init"}} {
		if args[0] == "add" {
			_ = os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644)
		}
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	qe := quota.NewEngine(st)
	gitMgr := gitwt.NewManager(st, cfg.Daemon.WorktreeRoot)
	coord := coordinator.New(cfg, st, gitMgr, events.NewBus(st), qe, models.NewClient(cfg, qe),
		map[string]adapter.AgentAdapter{"claude": adapter.NewMock("claude", "claude-sub", nil)})
	proj, _, err := gitMgr.EnsureProject(ctx, repoDir, "claude")
	if err != nil {
		t.Fatal(err)
	}
	ws, err := gitMgr.CreateWorktree(ctx, proj, "wt/hand")
	if err != nil {
		t.Fatal(err)
	}
	cl := New("http://reeve.local").WithHTTPClient(&http.Client{Transport: handlerTransport{h: api.NewServer(coord)}})

	lease, err := cl.BeginInteractive(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if lease.Path != ws.Path || !strings.HasPrefix(lease.ID, store.InteractiveLeasePrefix) {
		t.Fatalf("lease = %+v", lease)
	}
	if _, err := cl.BeginInteractive(ctx, ws.ID); err == nil || !strings.Contains(err.Error(), lease.ID) {
		t.Fatalf("second begin should name the holder, got %v", err)
	}

	if err := os.WriteFile(filepath.Join(ws.Path, "fix.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cp, err := cl.EndInteractive(ctx, ws.ID, lease.ID)
	if err != nil || cp == nil || cp.RunID != lease.ID {
		t.Fatalf("end: cp=%+v err=%v", cp, err)
	}
	if _, err := cl.EndInteractive(ctx, ws.ID, lease.ID); err == nil {
		t.Fatal("ending a released lease should fail")
	}

	// Attach: a session with a conversation is held busy until ended.
	sessProj, sess, err := cl.CreateSession(ctx, repoDir, "attach", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.SendPrompt(ctx, sess.ID, "hello"); err != nil {
		t.Fatal(err)
	}
	attach, err := cl.BeginAttach(ctx, sess.ID)
	if err != nil || attach.SessionID != sess.ID || attach.ExternalID == "" {
		t.Fatalf("attach: %+v %v", attach, err)
	}
	if _, err := cl.SendPrompt(ctx, sess.ID, "busy?"); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("prompt while attached: %v", err)
	}
	if _, err := cl.EndInteractive(ctx, attach.WorkspaceID, attach.ID); err != nil {
		t.Fatal(err)
	}
	if sessProj.ID != proj.ID {
		t.Fatalf("session project %s, want %s", sessProj.ID, proj.ID)
	}
}
