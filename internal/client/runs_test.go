package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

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

// newRunsTestDaemon serves a real API over HTTP with a mock orchestrator
// whose turns block until release is closed.
func newRunsTestDaemon(t *testing.T, handler adapter.MockHandler) (*Client, *store.Session) {
	t.Helper()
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
	t.Cleanup(func() { _ = st.Close() })
	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	coord := coordinator.New(cfg, st, gitwt.NewManager(st, cfg.Daemon.WorktreeRoot), events.NewBus(st), qe, models.NewClient(cfg, qe),
		map[string]adapter.AgentAdapter{"claude": adapter.NewMock("claude", "claude-sub", handler)})
	srv := httptest.NewServer(api.NewServer(coord))
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = coord.Shutdown(shutdownCtx)
		srv.CloseClientConnections()
		srv.Close()
	})
	cl := New(srv.URL)
	_, sess, err := cl.CreateSession(ctx, repoDir, "Runs", "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	return cl, sess
}

func TestStartPromptWaitRunAndReadEvents(t *testing.T) {
	ctx := context.Background()
	release := make(chan struct{})
	cl, sess := newRunsTestDaemon(t, func(ctx context.Context, _ adapter.RunRequest, emit func(adapter.StreamEvent)) (*adapter.RunResult, error) {
		emit(adapter.StreamEvent{Kind: "text", Text: "working"})
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &adapter.RunResult{FinalOutput: "all done"}, nil
	})

	run, err := cl.StartPrompt(ctx, sess.ID, "Go")
	if err != nil || run.Status != store.RunRunning {
		t.Fatalf("StartPrompt: %+v, err %v", run, err)
	}
	active, err := cl.ListActiveRuns(ctx)
	if err != nil || len(active) != 1 || active[0].ID != run.ID {
		t.Fatalf("ListActiveRuns: %+v, err %v", active, err)
	}

	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	_, err = cl.WaitRun(short, run.ID, 10*time.Millisecond)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitRun before finish: %v", err)
	}

	close(release)
	done, err := cl.WaitRun(ctx, run.ID, 10*time.Millisecond)
	if err != nil || done.Status != store.RunCompleted || done.FinalOutput != "all done" {
		t.Fatalf("WaitRun: %+v, err %v", done, err)
	}
	got, err := cl.GetRun(ctx, run.ID)
	if err != nil || got.ID != run.ID {
		t.Fatalf("GetRun: %+v, err %v", got, err)
	}
	evs, err := cl.ListRunEvents(ctx, run.ID)
	if err != nil || len(evs) == 0 {
		t.Fatalf("ListRunEvents: %+v, err %v", evs, err)
	}
	projects, err := cl.ListProjects(ctx)
	if err != nil || len(projects) != 1 {
		t.Fatalf("ListProjects: %+v, err %v", projects, err)
	}
	if active, _ := cl.ListActiveRuns(ctx); len(active) != 0 {
		t.Fatalf("active after finish: %+v", active)
	}
}

func TestWaitRunToleratesANonPositiveInterval(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"run":{"id":"run_1","status":"completed"}}`))
	}))
	defer srv.Close()
	run, err := New(srv.URL).WaitRun(ctx, "run_1", 0)
	if err != nil || run.Status != "completed" {
		t.Fatalf("run=%+v err=%v", run, err)
	}
}
