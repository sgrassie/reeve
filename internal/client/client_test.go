package client

import (
	"context"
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

type handlerTransport struct {
	h http.Handler
}

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func TestClientAgainstAPIServer(t *testing.T) {
	ctx := context.Background()
	repoDir := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	_ = os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "init")

	cfg := config.Default()
	cfg.Daemon.WorktreeRoot = t.TempDir()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	qe := quota.NewEngine(st)
	_ = qe.SyncConfigPools(ctx, cfg)
	bus := events.NewBus(st)
	gitMgr := gitwt.NewManager(st, cfg.Daemon.WorktreeRoot)
	modelClient := models.NewClient(cfg, qe)
	coord := coordinator.New(cfg, st, gitMgr, bus, qe, modelClient, map[string]adapter.AgentAdapter{
		"claude": adapter.NewMock("claude", "claude-sub", nil),
		"codex":  adapter.NewMock("codex", "codex-sub", nil),
	})
	apiSrv := api.NewServer(coord)

	cl := New("http://reeve.local").WithHTTPClient(&http.Client{
		Transport: handlerTransport{h: apiSrv},
	})

	health, err := cl.Health(ctx)
	if err != nil || health.Status != "ok" || len(health.Fleet.Agents) != 2 {
		t.Fatalf("unexpected health: %+v (err=%v)", health, err)
	}

	proj, sess, err := cl.CreateSession(ctx, repoDir, "Client Test", "claude", "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	run, err := cl.SendPrompt(ctx, sess.ID, "Hello orchestrator")
	if err != nil || run.Status != store.RunCompleted {
		t.Fatalf("SendPrompt: %+v (err=%v)", run, err)
	}

	switched, err := cl.SwitchOrchestrator(ctx, sess.ID, "codex", "")
	if err != nil || switched.OrchestratorAgent != "codex" {
		t.Fatalf("SwitchOrchestrator: %+v (err=%v)", switched, err)
	}

	entry, err := cl.PutMemory(ctx, proj.ID, "arch/ui", store.MemoryKindDecision, "Bubble Tea TUI talks via HTTP/SSE", []string{"tui"})
	if err != nil || entry.Status != store.MemoryStatusCanonical {
		t.Fatalf("PutMemory: %+v (err=%v)", entry, err)
	}
	entries, err := cl.ListMemory(ctx, proj.ID, "Bubble", "", "")
	if err != nil || len(entries) != 1 {
		t.Fatalf("ListMemory search: %+v (err=%v)", entries, err)
	}

	if err := cl.CalibrateQuota(ctx, "claude-sub", "5h", "2h30m"); err != nil {
		t.Fatalf("CalibrateQuota: %v", err)
	}
	pools, err := cl.QuotaSummary(ctx)
	if err != nil || len(pools) == 0 {
		t.Fatalf("QuotaSummary: %+v (err=%v)", pools, err)
	}
}

func TestSendPromptIgnoresClientTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"run":{"id":"run-1","status":"completed"}}`))
	}))
	defer srv.Close()

	cl := New(srv.URL)
	cl.httpClient.Timeout = 50 * time.Millisecond

	run, err := cl.SendPrompt(context.Background(), "sess-1", "hello")
	if err != nil {
		t.Fatalf("SendPrompt should not be bound by the short-request timeout: %v", err)
	}
	if run == nil || run.ID != "run-1" {
		t.Fatalf("unexpected run: %+v", run)
	}
}
