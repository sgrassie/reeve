package models

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stuart/reeve/internal/config"
)

// modelServer is a fake llama-server. It records the last chat request body.
type modelServer struct {
	*httptest.Server
	lastUser string
	delay    time.Duration
}

func newModelServer(t *testing.T, nCtx int, busy bool) *modelServer {
	t.Helper()
	ms := &modelServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/slots", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 0, "is_processing": busy, "n_ctx": nCtx}})
	})
	mux.HandleFunc("/props", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"total_slots": 1})
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"status":"ok"}`)) })
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		ms.lastUser = body.Messages[len(body.Messages)-1].Content
		select {
		case <-time.After(ms.delay):
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "ok"}}},
			"usage":   map[string]any{"prompt_tokens": 1, "completion_tokens": 1},
		})
	})
	ms.Server = httptest.NewServer(mux)
	t.Cleanup(ms.Close)
	return ms
}

func localConfig(baseURL string, mutate func(*config.ModelConfig)) *config.Config {
	cfg := config.Default()
	m := cfg.Models["local-llama"]
	m.BaseURL = baseURL + "/v1"
	if mutate != nil {
		mutate(&m)
	}
	cfg.Models["local-llama"] = m
	return cfg
}

func TestProbeStateCached(t *testing.T) {
	ms := newModelServer(t, 50176, true)
	c := NewClient(localConfig(ms.URL, nil), nil)
	if _, ok := c.ProbeState("local-llama"); ok {
		t.Fatal("probe state present before any probe")
	}
	if _, err := c.ProbeLlamaServer(context.Background(), "local-llama"); err != nil {
		t.Fatal(err)
	}
	got, ok := c.ProbeState("local-llama")
	if !ok || !got.Reachable || got.NCtx != 50176 || got.ActiveSlots != 1 || got.TotalSlots != 1 || got.At.IsZero() {
		t.Fatalf("probe state = %+v, %v", got, ok)
	}
	ms.Close()
	if _, err := c.ProbeLlamaServer(context.Background(), "local-llama"); err == nil {
		t.Fatal("probe of a closed server returned no error")
	}
	if got, _ := c.ProbeState("local-llama"); got.Reachable {
		t.Fatalf("closed server still reachable: %+v", got)
	}
}

func TestHealthy(t *testing.T) {
	ms := newModelServer(t, 4096, false)
	cfg := localConfig(ms.URL, nil)
	cfg.Models["remote"] = config.ModelConfig{BaseURL: "http://127.0.0.1:1/v1", Kind: config.ModelKindOpenAI}
	c := NewClient(cfg, nil)
	if !c.Healthy(context.Background(), "local-llama") {
		t.Fatal("running server reported unhealthy")
	}
	if !c.Healthy(context.Background(), "remote") {
		t.Fatal("non-llama kinds are assumed healthy")
	}
	ms.Close()
	if c.Healthy(context.Background(), "local-llama") {
		t.Fatal("closed server reported healthy")
	}
}

func TestContextTokensPrefersConfig(t *testing.T) {
	ms := newModelServer(t, 50176, false)
	configured := NewClient(localConfig(ms.URL, func(m *config.ModelConfig) { m.ContextTokens = 4096 }), nil)
	probed := NewClient(localConfig(ms.URL, nil), nil)
	if got := probed.ContextTokens("local-llama"); got != 0 {
		t.Fatalf("context before probe = %d, want 0", got)
	}
	for _, c := range []*Client{configured, probed} {
		if _, err := c.ProbeLlamaServer(context.Background(), "local-llama"); err != nil {
			t.Fatal(err)
		}
	}
	if got := configured.ContextTokens("local-llama"); got != 4096 {
		t.Fatalf("configured context = %d, want 4096", got)
	}
	if got := probed.ContextTokens("local-llama"); got != 50176 {
		t.Fatalf("probed context = %d, want 50176", got)
	}
}

func writeFiles(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func fill(n int, ch byte) []byte { return []byte(strings.Repeat(string(ch), n)) }

func TestFileBudget(t *testing.T) {
	ms := newModelServer(t, 0, false)
	c := NewClient(localConfig(ms.URL, func(m *config.ModelConfig) { m.ContextTokens = 1000 }), nil) // 1,800 bytes
	ws := writeFiles(t, map[string][]byte{"a.txt": fill(1000, 'a'), "b.txt": fill(1000, 'b'), "c.txt": fill(500, 'c')})
	res, err := c.Complete(context.Background(), CompleteRequest{
		ModelAlias: "local-llama", Prompt: "summarise", WorkspacePath: ws, ContextFiles: []string{"a.txt", "b.txt", "c.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.TruncatedFiles, []string{"b.txt"}) || !slices.Equal(res.OmittedFiles, []string{"c.txt"}) {
		t.Fatalf("truncated=%v omitted=%v", res.TruncatedFiles, res.OmittedFiles)
	}
	if n := strings.Count(ms.lastUser, "a"); n < 1000 {
		t.Fatalf("first file not sent whole: %d bytes", n)
	}
	if n := strings.Count(ms.lastUser, "b"); n < 700 || n > 810 {
		t.Fatalf("second file should fill the remaining 800 bytes, got %d", n)
	}
	if strings.Contains(ms.lastUser, "ccc") || !strings.Contains(ms.lastUser, "[truncated]") {
		t.Fatalf("omitted file sent or truncation marker missing")
	}
}

func TestFileBudgetSingleHugeAndBinary(t *testing.T) {
	ms := newModelServer(t, 0, false)
	c := NewClient(localConfig(ms.URL, func(m *config.ModelConfig) { m.ContextTokens = 10000 }), nil) // 18,000 bytes
	bin := make([]byte, 200*1024)
	_, _ = rand.Read(bin)
	ws := writeFiles(t, map[string][]byte{"huge.log": fill(1<<20, 'h'), "blob.bin": bin})
	res, err := c.Complete(context.Background(), CompleteRequest{
		ModelAlias: "local-llama", Prompt: "p", WorkspacePath: ws, ContextFiles: []string{"blob.bin", "huge.log"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(res.TruncatedFiles, "huge.log") {
		t.Fatalf("huge file not reported truncated: %+v", res)
	}
	// Binary content is not text a model can use, and each invalid byte
	// triples in size once JSON-encoded, so it is left out.
	if !slices.Equal(res.OmittedFiles, []string{"blob.bin"}) {
		t.Fatalf("omitted = %v, want the binary file", res.OmittedFiles)
	}
	if len(ms.lastUser) > 18000+512 {
		t.Fatalf("request carried %d bytes, over the 18,000-byte budget", len(ms.lastUser))
	}
}

func TestFileBudgetCutInsideMultibyteRune(t *testing.T) {
	ms := newModelServer(t, 0, false)
	c := NewClient(localConfig(ms.URL, func(m *config.ModelConfig) { m.ContextTokens = 1000 }), nil) // 1,800 bytes
	ws := writeFiles(t, map[string][]byte{"utf8.txt": []byte(strings.Repeat("é", 2000))})            // 4,000 bytes
	res, err := c.Complete(context.Background(), CompleteRequest{ModelAlias: "local-llama", Prompt: "p", WorkspacePath: ws, ContextFiles: []string{"utf8.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.OmittedFiles) != 0 || !slices.Equal(res.TruncatedFiles, []string{"utf8.txt"}) || !strings.Contains(ms.lastUser, "éééé") {
		t.Fatalf("a text file cut mid-character was treated as binary: %+v", res)
	}
}

func TestFileBudgetUnknownContext(t *testing.T) {
	ms := newModelServer(t, 0, false)
	c := NewClient(localConfig(ms.URL, nil), nil)
	ws := writeFiles(t, map[string][]byte{"a.txt": fill(40*1024, 'Q'), "b.txt": fill(40*1024, 'Z')})
	res, err := c.Complete(context.Background(), CompleteRequest{
		ModelAlias: "local-llama", Prompt: "p", WorkspacePath: ws, ContextFiles: []string{"a.txt", "b.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(ms.lastUser, "Q") != 32*1024 || strings.Count(ms.lastUser, "Z") != 32*1024 {
		t.Fatalf("expected each file cut at 32 KB")
	}
	if !slices.Equal(res.TruncatedFiles, []string{"a.txt", "b.txt"}) || len(res.OmittedFiles) != 0 {
		t.Fatalf("truncated=%v omitted=%v", res.TruncatedFiles, res.OmittedFiles)
	}
}

func TestPerModelTimeoutBeyondClientDefault(t *testing.T) {
	ms := newModelServer(t, 0, false)
	ms.delay = 1500 * time.Millisecond
	short := NewClient(localConfig(ms.URL, func(m *config.ModelConfig) { m.TimeoutSec = 1 }), nil)
	if short.http.Timeout != 0 {
		t.Fatalf("client-wide timeout = %v, want none", short.http.Timeout)
	}
	if _, err := short.Complete(context.Background(), CompleteRequest{ModelAlias: "local-llama", Prompt: "p"}); err == nil {
		t.Fatal("1 s timeout did not fire for a 1.5 s response")
	}
	long := NewClient(localConfig(ms.URL, func(m *config.ModelConfig) { m.TimeoutSec = 3 }), nil)
	if _, err := long.Complete(context.Background(), CompleteRequest{ModelAlias: "local-llama", Prompt: "p"}); err != nil {
		t.Fatalf("3 s timeout: %v", err)
	}
}

func TestCompleteServerDown(t *testing.T) {
	ms := newModelServer(t, 0, false)
	c := NewClient(localConfig(ms.URL, nil), nil)
	ms.Close()
	start := time.Now()
	_, err := c.Complete(context.Background(), CompleteRequest{ModelAlias: "local-llama", Prompt: "p"})
	if err == nil || !strings.Contains(err.Error(), "local-llama") {
		t.Fatalf("err = %v, want one naming the alias", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("refused connection took %v", time.Since(start))
	}
}

func TestListModelsLocalFields(t *testing.T) {
	ms := newModelServer(t, 50176, false)
	cfg := localConfig(ms.URL, func(m *config.ModelConfig) { m.WorkerAgent, m.WorkerModel = "opencode", "llamacpp/qwen4" })
	cfg.Pools["api"] = config.PoolConfig{PlanType: config.PlanAPI}
	cfg.Models["remote"] = config.ModelConfig{Pool: "api", Kind: config.ModelKindOpenAI}
	c := NewClient(cfg, nil)
	byAlias := func() map[string]ModelInfo {
		out := map[string]ModelInfo{}
		for _, m := range c.ListModels() {
			out[m.Alias] = m
		}
		return out
	}
	before := byAlias()
	if before["local-llama"].Reachable != nil {
		t.Fatal("reachable set before any probe")
	}
	if _, err := c.ProbeLlamaServer(context.Background(), "local-llama"); err != nil {
		t.Fatal(err)
	}
	local, remote := byAlias()["local-llama"], byAlias()["remote"]
	if !local.Free || local.ContextTokens != 50176 || local.MaxParallel != 1 ||
		local.WorkerAgent != "opencode" || local.WorkerModel != "llamacpp/qwen4" || local.Reachable == nil || !*local.Reachable {
		t.Fatalf("local info = %+v", local)
	}
	if remote.Free || remote.WorkerAgent != "" {
		t.Fatalf("remote info = %+v", remote)
	}
	raw, _ := json.Marshal(local)
	if !strings.Contains(string(raw), `"context_tokens":50176`) || !strings.Contains(string(raw), `"free":true`) {
		t.Fatalf("json = %s", raw)
	}
}
