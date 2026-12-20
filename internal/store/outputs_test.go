package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestOutputRecordsListAndDelete(t *testing.T) {
	ctx := context.Background()
	st, _ := Open(":memory:")
	defer st.Close()
	proj, _ := st.UpsertProject(ctx, "demo", t.TempDir(), "main", "claude")

	out, err := st.RecordOutput(ctx, Output{ProjectID: proj.ID, Path: "reports/summary.md", Size: 5, ContentType: "text/markdown", SHA256: "aa", SessionID: "sess_1", RunID: "run_1", AgentID: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if out.ID == "" || out.Path != "reports/summary.md" || out.Size != 5 || out.AgentID != "claude" {
		t.Fatalf("record = %+v", out)
	}

	// Replacing keeps the ID and creation time but updates the rest.
	again, err := st.RecordOutput(ctx, Output{ProjectID: proj.ID, Path: "reports/summary.md", Size: 8, ContentType: "text/markdown", SHA256: "bb", AgentID: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != out.ID || again.Size != 8 || again.AgentID != "codex" || again.SessionID != "" || !again.CreatedAt.Equal(out.CreatedAt) {
		t.Fatalf("replace = %+v", again)
	}

	if _, err := st.RecordOutput(ctx, Output{ProjectID: proj.ID, Path: "chart.png", Size: 4, ContentType: "image/png"}); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListOutputs(ctx, proj.ID)
	if err != nil || len(list) != 2 || list[0].Path != "chart.png" || list[1].Path != "reports/summary.md" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if _, err := st.GetOutput(ctx, proj.ID, "missing.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := st.DeleteOutput(ctx, proj.ID, "chart.png"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteOutput(ctx, proj.ID, "chart.png"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := st.RecordOutput(ctx, Output{ProjectID: "proj_missing", Path: "a.txt"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing project: %v", err)
	}
}

func TestOutputPathsStayInsideTheOutputsFolder(t *testing.T) {
	for _, bad := range []string{"", "../x", "/etc/passwd", "a/../b", ".hidden", "a/.git/x", "a\\b", "sp ace.md", "a//b", "x/", "./x", strings.Repeat("a", 201)} {
		if _, err := CleanOutputPath(bad); err == nil {
			t.Errorf("path %q was accepted", bad)
		}
	}
	for _, good := range []string{"notes.txt", "a/b/c/d.json", "Report_v2-final.md"} {
		if _, err := CleanOutputPath(good); err != nil {
			t.Errorf("path %q: %v", good, err)
		}
	}
}
