package outputs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/store"
)

func setup(t *testing.T) (*Area, *store.Store, *store.Project, string) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	proj, _ := st.UpsertProject(context.Background(), "demo", t.TempDir(), "main", "claude")
	root := t.TempDir()
	return New(root, st), st, proj, root
}

func TestPutWritesARealFileAndRecordsIt(t *testing.T) {
	ctx := context.Background()
	a, st, proj, root := setup(t)

	out, err := a.Put(ctx, Write{ProjectID: proj.ID, Path: "reports/summary.md", Content: []byte("# Hi\n"), SessionID: "sess_1", RunID: "run_1", AgentID: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Size != 5 || !strings.HasPrefix(out.ContentType, "text/markdown") || len(out.SHA256) != 64 || out.RunID != "run_1" {
		t.Fatalf("put = %+v", out)
	}
	onDisk, err := os.ReadFile(filepath.Join(root, proj.ID, "reports", "summary.md"))
	if err != nil || string(onDisk) != "# Hi\n" {
		t.Fatalf("file on disk = %q, %v", onDisk, err)
	}
	if a.Dir(proj.ID) != filepath.Join(root, proj.ID) {
		t.Fatalf("dir = %s", a.Dir(proj.ID))
	}

	if _, err := a.Put(ctx, Write{ProjectID: proj.ID, Path: "chart.png", Content: []byte("\x89PNG\r\n\x1a\nxxxx")}); err != nil {
		t.Fatal(err)
	}
	list, _ := a.List(ctx, proj.ID)
	if len(list) != 2 || list[0].ContentType != "image/png" {
		t.Fatalf("list = %+v", list)
	}

	meta, body, err := a.Read(ctx, proj.ID, "reports/summary.md")
	if err != nil || meta.ID != out.ID || !bytes.Equal(body, []byte("# Hi\n")) {
		t.Fatalf("read = %+v %q %v", meta, body, err)
	}

	if err := a.Delete(ctx, proj.ID, "reports/summary.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, proj.ID, "reports", "summary.md")); !os.IsNotExist(err) {
		t.Fatalf("file still there: %v", err)
	}
	if _, err := st.GetOutput(ctx, proj.ID, "reports/summary.md"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("record still there: %v", err)
	}
	if _, _, err := a.Read(ctx, proj.ID, "reports/summary.md"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("read deleted: %v", err)
	}
}

func TestPutRefusesBadPathsBigFilesAndUnknownProjects(t *testing.T) {
	ctx := context.Background()
	a, _, proj, root := setup(t)
	for _, bad := range []string{"../escape.txt", "/etc/passwd", ".env"} {
		if _, err := a.Put(ctx, Write{ProjectID: proj.ID, Path: bad, Content: []byte("x")}); err == nil {
			t.Errorf("path %q accepted", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "escape.txt")); err == nil {
		t.Fatal("a file escaped the outputs folder")
	}
	if _, err := a.Put(ctx, Write{ProjectID: proj.ID, Path: "big.bin", Content: make([]byte, MaxFileBytes+1)}); err == nil {
		t.Error("oversized file accepted")
	}
	if _, err := a.Put(ctx, Write{ProjectID: "../proj", Path: "a.txt", Content: []byte("x")}); err == nil {
		t.Error("bad project ID accepted")
	}
	if _, err := a.Put(ctx, Write{ProjectID: "proj_missing", Path: "a.txt", Content: []byte("x")}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing project: %v", err)
	}
}

func TestAProjectHasATotalCap(t *testing.T) {
	ctx := context.Background()
	a, _, proj, _ := setup(t)
	a.maxProjectBytes = 10
	if _, err := a.Put(ctx, Write{ProjectID: proj.ID, Path: "a.txt", Content: []byte("123456")}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Put(ctx, Write{ProjectID: proj.ID, Path: "b.txt", Content: []byte("123456")}); err == nil {
		t.Fatal("went over the project cap")
	}
	// Replacing a file counts only the difference.
	if _, err := a.Put(ctx, Write{ProjectID: proj.ID, Path: "a.txt", Content: []byte("1234567890")}); err != nil {
		t.Fatalf("replace within cap: %v", err)
	}
}
