package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTOML(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestModelWorkerFieldsMerge(t *testing.T) {
	global := writeTOML(t, "global.toml", `
[models.local-llama]
context_tokens = 16384
max_parallel = 2
worker_agent = "opencode"
worker_model = "llamacpp/old"
worker_strengths = ["testing"]
`)
	project := writeTOML(t, "project.toml", `
[models.local-llama]
context_tokens = 50176
worker_model = "llamacpp/qwen4"
`)
	cfg, err := LoadFiles(global, project)
	if err != nil {
		t.Fatal(err)
	}
	m := cfg.Models["local-llama"]
	if m.ContextTokens != 50176 || m.WorkerModel != "llamacpp/qwen4" {
		t.Fatalf("project values not applied: %+v", m)
	}
	if m.MaxParallel != 2 || m.WorkerAgent != "opencode" || !slices.Equal(m.WorkerStrengths, []string{"testing"}) {
		t.Fatalf("global values lost: %+v", m)
	}
}

func TestValidateModelWorker(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*ModelConfig)
		wantErr string
	}{
		{"negative context", func(m *ModelConfig) { m.ContextTokens = -1 }, "context_tokens"},
		{"negative parallel", func(m *ModelConfig) { m.MaxParallel = -1 }, "max_parallel"},
		{"agent without model", func(m *ModelConfig) { m.WorkerAgent = "opencode" }, "worker_model"},
		{"model without agent", func(m *ModelConfig) { m.WorkerModel = "llamacpp/qwen4" }, "worker_agent"},
		{"unknown agent", func(m *ModelConfig) { m.WorkerAgent, m.WorkerModel = "nope", "x" }, `"nope"`},
		{"valid pair", func(m *ModelConfig) { m.WorkerAgent, m.WorkerModel = "opencode", "llamacpp/qwen4" }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Default()
			m := cfg.Models["local-llama"]
			tt.mutate(&m)
			cfg.Models["local-llama"] = m
			err := cfg.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if got := cfg.Models["local-llama"].WorkerStrengths; !slices.Equal(got, DefaultWorkerStrengths) {
					t.Fatalf("worker strengths = %v", got)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want mention of %s", err, tt.wantErr)
			}
		})
	}
}

func TestValidateLeavesStrengthsEmptyWithoutWorker(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Models["local-llama"].WorkerStrengths; len(got) != 0 {
		t.Fatalf("worker strengths = %v without a declared worker", got)
	}
}

func TestLlamaServerDefaultTimeout(t *testing.T) {
	cfg := Default()
	if got := cfg.Models["local-llama"].TimeoutSec; got != 300 {
		t.Fatalf("default local-llama timeout = %d, want 300", got)
	}
	cfg.Models["llama"] = ModelConfig{Kind: ModelKindLlamaServer}
	cfg.Models["remote"] = ModelConfig{Kind: ModelKindOpenAI}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Models["llama"].TimeoutSec; got != 300 {
		t.Fatalf("llama_server timeout = %d, want 300", got)
	}
	if got := cfg.Models["remote"].TimeoutSec; got != 120 {
		t.Fatalf("openai timeout = %d, want 120", got)
	}
}

func workerConfig() *Config {
	cfg := Default()
	cfg.Models["b-local"] = ModelConfig{Pool: "local-llama", Kind: ModelKindLlamaServer, WorkerAgent: "opencode", WorkerModel: "llamacpp/qwen4"}
	cfg.Models["a-plain"] = ModelConfig{Pool: "local-llama", Kind: ModelKindLlamaServer}
	return cfg
}

func TestWorkerModelLookup(t *testing.T) {
	cfg := workerConfig()
	alias, mc, ok := cfg.WorkerModel("opencode", "llamacpp/qwen4")
	if !ok || alias != "b-local" || mc.Pool != "local-llama" {
		t.Fatalf("got %q %+v %v", alias, mc, ok)
	}
	if _, _, ok := cfg.WorkerModel("claude", "llamacpp/qwen4"); ok {
		t.Fatal("matched the wrong agent")
	}
	if _, _, ok := cfg.WorkerModel("opencode", ""); ok {
		t.Fatal("matched an empty model")
	}
	cfg.Models["a-dup"] = cfg.Models["b-local"]
	if alias, _, _ := cfg.WorkerModel("opencode", "llamacpp/qwen4"); alias != "a-dup" {
		t.Fatalf("alias = %q, want the lowest", alias)
	}
}

func TestLocalModel(t *testing.T) {
	cfg := workerConfig()
	if alias, _, ok := cfg.LocalModel(); !ok || alias != "b-local" {
		t.Fatalf("got %q %v, want the worker-declaring alias", alias, ok)
	}
	delete(cfg.Models, "b-local")
	if alias, _, ok := cfg.LocalModel(); !ok || alias != "a-plain" {
		t.Fatalf("got %q %v, want first local alias", alias, ok)
	}
	cfg.Models = map[string]ModelConfig{"api": {Pool: "claude-sub"}}
	if _, _, ok := cfg.LocalModel(); ok {
		t.Fatal("a non-local pool counted as local")
	}
}

func TestParallel(t *testing.T) {
	for _, tt := range []struct {
		m    ModelConfig
		want int
	}{
		{ModelConfig{Kind: ModelKindLlamaServer}, 1},
		{ModelConfig{Kind: ModelKindLlamaServer, MaxParallel: 3}, 3},
		{ModelConfig{Kind: ModelKindOpenAI}, 0},
		{ModelConfig{Kind: ModelKindOpenAI, MaxParallel: 2}, 2},
	} {
		if got := tt.m.Parallel(); got != tt.want {
			t.Errorf("%+v Parallel() = %d, want %d", tt.m, got, tt.want)
		}
	}
}

func TestProjectCanSwitchOffGlobalWorker(t *testing.T) {
	global := writeTOML(t, "global.toml", `
[models.local-llama]
context_tokens = 16384
max_parallel = 2
worker_agent = "opencode"
worker_model = "llamacpp/qwen4"
worker_strengths = ["testing"]
`)
	project := writeTOML(t, "project.toml", `
[models.local-llama]
context_tokens = 0
max_parallel = 0
worker_agent = ""
worker_model = ""
worker_strengths = []
`)
	cfg, err := LoadFiles(global, project)
	if err != nil {
		t.Fatal(err)
	}
	m := cfg.Models["local-llama"]
	if m.WorkerAgent != "" || m.WorkerModel != "" || m.ContextTokens != 0 || m.MaxParallel != 0 || len(m.WorkerStrengths) != 0 {
		t.Fatalf("project could not reset the global worker fields: %+v", m)
	}
	if _, _, ok := cfg.WorkerModel("opencode", "llamacpp/qwen4"); ok {
		t.Fatal("worker still declared for this project")
	}
}
