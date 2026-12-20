// Package outputs keeps each project's deliverables (reports, charts,
// exports) as real files in the daemon's state folder, one folder per
// project, outside every worktree. The store records what each file is and
// who wrote it.
package outputs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"time"

	"github.com/stuart/reeve/internal/store"
)

// MaxFileBytes caps one output file.
const MaxFileBytes = 10 << 20

// MaxProjectBytes caps all of one project's outputs together.
const MaxProjectBytes = 512 << 20

// Write is one file to save. SessionID, RunID and AgentID say who wrote it.
type Write struct {
	ProjectID string
	Path      string
	Content   []byte
	SessionID string
	RunID     string
	AgentID   string
}

// Area is the outputs folder: root/<project_id>/<path>.
type Area struct {
	root            string
	st              *store.Store
	maxProjectBytes int64
}

// New returns the outputs area rooted at root.
func New(root string, st *store.Store) *Area {
	return &Area{root: root, st: st, maxProjectBytes: MaxProjectBytes}
}

var projectIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Dir is the project's outputs folder on the daemon's machine.
func (a *Area) Dir(projectID string) string {
	return filepath.Join(a.root, projectID)
}

// projectRoot opens the project's folder as an os.Root, so no path can
// reach outside it even through a symlink.
func (a *Area) projectRoot(projectID string, create bool) (*os.Root, error) {
	if !projectIDPattern.MatchString(projectID) {
		return nil, fmt.Errorf("invalid project ID %q", projectID)
	}
	if create {
		if err := os.MkdirAll(a.Dir(projectID), 0o700); err != nil {
			return nil, fmt.Errorf("create outputs folder: %w", err)
		}
	}
	return os.OpenRoot(a.Dir(projectID))
}

func contentType(p string, content []byte) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	}
	if t := mime.TypeByExtension(path.Ext(p)); t != "" {
		return t
	}
	return http.DetectContentType(content)
}

// Put saves a file, replacing any at the same path.
func (a *Area) Put(ctx context.Context, w Write) (*store.Output, error) {
	p, err := store.CleanOutputPath(w.Path)
	if err != nil {
		return nil, err
	}
	if len(w.Content) > MaxFileBytes {
		return nil, fmt.Errorf("output is %d bytes; the limit is %d", len(w.Content), MaxFileBytes)
	}
	if !projectIDPattern.MatchString(w.ProjectID) {
		return nil, fmt.Errorf("invalid project ID %q", w.ProjectID)
	}
	if _, err := a.st.GetProject(ctx, w.ProjectID); err != nil {
		return nil, err
	}
	if err := a.checkCap(ctx, w.ProjectID, p, int64(len(w.Content))); err != nil {
		return nil, err
	}
	root, err := a.projectRoot(w.ProjectID, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if dir := path.Dir(p); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create output folder: %w", err)
		}
	}
	// Write beside the target and rename, so a reader never sees half a file.
	tmp := path.Join(path.Dir(p), fmt.Sprintf(".tmp-%d-%s", time.Now().UnixNano(), path.Base(p)))
	if err := root.WriteFile(tmp, w.Content, 0o600); err != nil {
		return nil, fmt.Errorf("write output: %w", err)
	}
	if err := root.Rename(tmp, p); err != nil {
		_ = root.Remove(tmp)
		return nil, fmt.Errorf("write output: %w", err)
	}
	sum := sha256.Sum256(w.Content)
	return a.st.RecordOutput(ctx, store.Output{
		ProjectID: w.ProjectID, Path: p, Size: int64(len(w.Content)),
		ContentType: contentType(p, w.Content), SHA256: hex.EncodeToString(sum[:]),
		SessionID: w.SessionID, RunID: w.RunID, AgentID: w.AgentID,
	})
}

func (a *Area) checkCap(ctx context.Context, projectID, p string, size int64) error {
	list, err := a.st.ListOutputs(ctx, projectID)
	if err != nil {
		return err
	}
	total := size
	for _, o := range list {
		if o.Path != p {
			total += o.Size
		}
	}
	if total > a.maxProjectBytes {
		return fmt.Errorf("the project's outputs would total %d bytes; the limit is %d: delete some first", total, a.maxProjectBytes)
	}
	return nil
}

// List returns the project's outputs by path.
func (a *Area) List(ctx context.Context, projectID string) ([]*store.Output, error) {
	return a.st.ListOutputs(ctx, projectID)
}

// Read returns one output and its content, or store.ErrNotFound.
func (a *Area) Read(ctx context.Context, projectID, p string) (*store.Output, []byte, error) {
	if _, err := store.CleanOutputPath(p); err != nil {
		return nil, nil, err
	}
	meta, err := a.st.GetOutput(ctx, projectID, p)
	if err != nil {
		return nil, nil, err
	}
	root, err := a.projectRoot(projectID, false)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	body, err := root.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("output %s is recorded but its file is gone: %w", p, store.ErrNotFound)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read output: %w", err)
	}
	return meta, body, nil
}

// Delete removes an output's file and its record.
func (a *Area) Delete(ctx context.Context, projectID, p string) error {
	if _, err := store.CleanOutputPath(p); err != nil {
		return err
	}
	if _, err := a.st.GetOutput(ctx, projectID, p); err != nil {
		return err
	}
	if root, err := a.projectRoot(projectID, false); err == nil {
		err := root.Remove(p)
		root.Close()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("delete output: %w", err)
		}
	}
	return a.st.DeleteOutput(ctx, projectID, p)
}
