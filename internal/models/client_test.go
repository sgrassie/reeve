package models

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stuart/reeve/internal/config"
	"github.com/stuart/reeve/internal/quota"
	"github.com/stuart/reeve/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResp(status int, v any) *http.Response {
	b, _ := json.Marshal(v)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}

func TestModelCompleteAndLlamaProbe(t *testing.T) {
	hc := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/v1/chat/completions":
				return jsonResp(http.StatusOK, map[string]any{
					"model": "qwen-local",
					"choices": []map[string]any{
						{"message": map[string]any{"content": "Summary looks clean."}},
					},
					"usage": map[string]any{
						"prompt_tokens":     120,
						"completion_tokens": 30,
						"total_tokens":      150,
					},
				}), nil
			case "/slots":
				return jsonResp(http.StatusOK, []map[string]any{
					{"id": 0, "is_processing": true, "n_ctx": 32768},
					{"id": 1, "is_processing": false, "n_ctx": 32768},
				}), nil
			case "/props":
				return jsonResp(http.StatusOK, map[string]any{
					"total_slots": 2,
					"model_path":  "/models/qwen.gguf",
				}), nil
			default:
				return jsonResp(http.StatusNotFound, map[string]any{"error": "not found"}), nil
			}
		}),
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.Models["local-llama"] = config.ModelConfig{
		BaseURL:    "http://llama.local/v1",
		Model:      "qwen-local",
		Pool:       "local-llama",
		Kind:       config.ModelKindLlamaServer,
		TimeoutSec: 10,
	}

	qe := quota.NewEngine(st)
	if err := qe.SyncConfigPools(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	wsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsDir, "note.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}

	client := NewClient(cfg, qe).WithHTTPClient(hc)
	res, err := client.Complete(context.Background(), CompleteRequest{
		ModelAlias:    "local-llama",
		Prompt:        "Summarise note.txt",
		ContextFiles:  []string{"note.txt"},
		WorkspacePath: wsDir,
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if res.Content != "Summary looks clean." || res.InputTokens != 120 || res.OutputTokens != 30 {
		t.Fatalf("unexpected response: %+v", res)
	}

	// Ensure path traversal is rejected.
	if _, err := client.Complete(context.Background(), CompleteRequest{
		ModelAlias:    "local-llama",
		Prompt:        "escape",
		ContextFiles:  []string{"../etc/passwd"},
		WorkspacePath: wsDir,
	}); err == nil || !strings.Contains(err.Error(), "escapes workspace") {
		t.Fatalf("expected path traversal rejection, got %v", err)
	}

	meta, err := client.ProbeLlamaServer(context.Background(), "local-llama")
	if err != nil {
		t.Fatalf("ProbeLlamaServer: %v", err)
	}
	if meta["active_slots"] != 1 || meta["total_slots"] != float64(2) {
		t.Fatalf("unexpected probe meta: %+v", meta)
	}

	summary, err := qe.Summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	foundLocal := false
	for _, ps := range summary {
		if ps.Pool.ID == "local-llama" {
			foundLocal = true
			if ps.Windows["local"].Usage.TotalTokens != 150 {
				t.Fatalf("expected 150 recorded tokens, got %+v", ps.Windows["local"].Usage)
			}
			if ps.Windows["local"].UtilizationPct == nil || *ps.Windows["local"].UtilizationPct != 50 {
				t.Fatalf("expected 50%% slot utilization, got %+v", ps.Windows["local"].UtilizationPct)
			}
		}
	}
	if !foundLocal {
		t.Fatalf("local-llama pool missing from summary")
	}
}

func TestModelContextFilesStayInWorkspace(t *testing.T) {
	ws := t.TempDir()
	const configPath = ".agents/mcp_config.json"
	if err := os.Mkdir(filepath.Join(ws, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(ws, configPath): "run credential",
		filepath.Join(ws, "file.txt"): strings.Repeat("a", maxContextFileBytes) + "truncated part",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("external secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"escape": outside, "config-link": configPath, "inside": "file.txt"} {
		if err := os.Symlink(target, filepath.Join(ws, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{outside, "escape", configPath, "config-link"} {
		if _, _, _, err := readContextFiles(ws, []string{path}, 0); err == nil {
			t.Errorf("expected %q to be rejected", path)
		}
	}
	attached, _, _, err := readContextFiles(ws, []string{"inside"}, 0)
	if err != nil || !strings.Contains(attached, "[truncated]") || strings.Contains(attached, "truncated part") {
		t.Fatalf("expected a truncated in-workspace attachment, length=%d, error=%v", len(attached), err)
	}
}
