package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/api"
	"github.com/stuart/reeve/internal/client"
	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/coordinator"
	"github.com/stuart/reeve/internal/events"
	"github.com/stuart/reeve/internal/gitwt"
	"github.com/stuart/reeve/internal/models"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
	"github.com/stuart/reeve/internal/tunnel"
)

func TestTokenCommandPrintsTheDaemonToken(t *testing.T) {
	cfg := config.Default()
	cfg.Daemon.DBPath = filepath.Join(t.TempDir(), "reeve.db")
	var out bytes.Buffer
	if err := cmdToken(&out, cfg); err == nil || !strings.Contains(err.Error(), "reeve daemon") {
		t.Fatalf("no token yet: %v", err)
	}
	tok, err := cfg.Daemon.LoadOrCreateAPIToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmdToken(&out, cfg); err != nil {
		t.Fatal(err)
	}
	if out.String() != tok+"\n" {
		t.Fatalf("printed %q", out.String())
	}
}

func TestParseConnectArgs(t *testing.T) {
	got, err := parseConnectArgs([]string{"me@box", "--web", "--remote-port", "7500", "--local-port", "9000",
		"--project", "/srv/app", "--remote-reeve", "~/go/bin/reeve", "--ssh-option", "Port=2222", "--no-open"})
	if err != nil {
		t.Fatal(err)
	}
	want := connectArgs{
		web: true, noOpen: true, project: "/srv/app",
		opts: tunnel.Options{Target: "me@box", RemotePort: 7500, LocalPort: 9000, RemoteReeve: "~/go/bin/reeve", SSHArgs: []string{"-o", "Port=2222"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}

	// Flags may come before the target too.
	got, err = parseConnectArgs([]string{"--web", "box"})
	if err != nil || got.opts.Target != "box" || !got.web {
		t.Fatalf("got %+v err %v", got, err)
	}
	for _, bad := range [][]string{nil, {"a", "b"}, {"--bogus", "box"},
		{"box", "--remote-port", "0"}, {"box", "--remote-port", "-1"}, {"box", "--remote-port", "65536"},
		{"box", "--local-port", "-1"}, {"box", "--local-port", "70000"}} {
		if _, err := parseConnectArgs(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestWebLoginURL(t *testing.T) {
	if got := webLoginURL("http://127.0.0.1:9000", "a b&c"); got != "http://127.0.0.1:9000/?token=a+b%26c" {
		t.Fatalf("got %q", got)
	}
}

func TestRemoteProjectDirPrefersFlagThenLastActiveThenDefault(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"commit", "--allow-empty", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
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
	coord := coordinator.New(cfg, st, gitwt.NewManager(st, cfg.Daemon.WorktreeRoot), events.NewBus(st), qe, models.NewClient(cfg, qe),
		map[string]adapter.AgentAdapter{"claude": adapter.NewMock("claude", "claude-sub", nil)})
	srv := httptest.NewServer(api.NewServer(coord).WithDefaultProjectDir("/remote/default"))
	defer srv.Close()
	cl := client.New(srv.URL).WithHTTPClient(http.DefaultClient)

	if dir, err := remoteProjectDir(ctx, cl, "/explicit"); err != nil || dir != "/explicit" {
		t.Fatalf("flag: %q %v", dir, err)
	}
	if dir, err := remoteProjectDir(ctx, cl, ""); err != nil || dir != "/remote/default" {
		t.Fatalf("default: %q %v", dir, err)
	}
	proj, _, err := coord.EnsureProject(ctx, repo, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coord.SetActiveProject(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	if dir, err := remoteProjectDir(ctx, cl, ""); err != nil || dir != proj.RootPath {
		t.Fatalf("last active: %q %v (want %q)", dir, err, proj.RootPath)
	}
}
