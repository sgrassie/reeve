package coordinator

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/adapter"
	"github.com/stuart/reeve/internal/mcpserver"
	"github.com/stuart/reeve/internal/store"
)

func TestAgentsSaveAndReadOutputs(t *testing.T) {
	ctx := context.Background()
	c, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	scope := mcpserver.RunScope{ProjectID: proj.ID, SessionID: sess.ID, RunID: "run_1", AgentID: "codex", Role: store.RoleWorker}
	subID, ch := c.bus.Subscribe(64)
	defer c.bus.Unsubscribe(subID)

	out, err := c.PutOutputFile(ctx, scope, mcpserver.FilesPutInput{Path: "reports/perf.md", Content: "# Perf\n"})
	if err != nil {
		t.Fatal(err)
	}
	if out.SessionID != sess.ID || out.RunID != "run_1" || out.AgentID != "codex" {
		t.Fatalf("writer not recorded: %+v", out)
	}
	if got, err := os.ReadFile(filepath.Join(c.OutputsDir(proj.ID), "reports", "perf.md")); err != nil || string(got) != "# Perf\n" {
		t.Fatalf("on disk = %q, %v", got, err)
	}
	for ev := range ch {
		if ev.Type == "output.saved" {
			break
		}
	}

	png := []byte("\x89PNG\r\n\x1a\nxxxx")
	if _, err := c.PutOutputFile(ctx, scope, mcpserver.FilesPutInput{Path: "chart.png", Content: base64.StdEncoding.EncodeToString(png), Encoding: "base64"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutOutputFile(ctx, scope, mcpserver.FilesPutInput{Path: "x.bin", Content: "!!", Encoding: "base64"}); err == nil {
		t.Fatal("bad base64 accepted")
	}
	if _, err := c.PutOutputFile(ctx, scope, mcpserver.FilesPutInput{Path: "x.txt", Content: "x", Encoding: "hex"}); err == nil {
		t.Fatal("unknown encoding accepted")
	}

	list, err := c.ListOutputFiles(ctx, scope)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	text, err := c.ReadOutputFile(ctx, scope, "reports/perf.md")
	if err != nil || text.Encoding != "text" || text.Content != "# Perf\n" {
		t.Fatalf("read text = %+v, %v", text, err)
	}
	bin, err := c.ReadOutputFile(ctx, scope, "chart.png")
	if err != nil || bin.Encoding != "base64" || bin.Content != base64.StdEncoding.EncodeToString(png) {
		t.Fatalf("read binary = %+v, %v", bin, err)
	}
}

func TestUsersUploadAndDeleteOutputs(t *testing.T) {
	ctx := context.Background()
	c, proj, _ := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	out, err := c.UploadOutput(ctx, proj.ID, "brief.txt", []byte("hello"))
	if err != nil || out.AgentID != "" || out.Size != 5 {
		t.Fatalf("upload = %+v, %v", out, err)
	}
	meta, body, err := c.OutputFile(ctx, proj.ID, "brief.txt")
	if err != nil || meta.ID != out.ID || string(body) != "hello" {
		t.Fatalf("file = %+v %q %v", meta, body, err)
	}
	if err := c.DeleteOutput(ctx, proj.ID, "brief.txt"); err != nil {
		t.Fatal(err)
	}
	if list, _ := c.Outputs(ctx, proj.ID); len(list) != 0 {
		t.Fatalf("still listed: %+v", list)
	}
}

func TestBriefsMentionTheOutputsArea(t *testing.T) {
	ctx := context.Background()
	c, proj, sess := newTestCoordinator(t, 2, adapter.NewMock("codex", "codex-sub", nil))
	if b := c.buildOrchestratorSystemBrief(ctx, sess); !strings.Contains(b, "files_put") {
		t.Errorf("orchestrator brief lacks files_put:\n%s", b)
	}
	if b := c.buildWorkerSystemBrief(ctx, proj.ID, "codex", "", 2048); !strings.Contains(b, "files_put") {
		t.Errorf("worker brief lacks files_put:\n%s", b)
	}
}
