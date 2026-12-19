package adapter

import (
	"reflect"
	"testing"

	"github.com/stuart/reeve/internal/config"
)

func TestInteractiveResumeCommands(t *testing.T) {
	cfg := config.AgentConfig{Env: map[string]string{"K": "v"}}
	cases := []struct {
		name    string
		resumer InteractiveResumer
		binary  string
		args    []string
	}{
		{"claude", NewClaude(cfg), "claude", []string{"--resume", "ext-1", "--model", "m"}},
		{"codex", NewCodex(cfg), "codex", []string{"resume", "ext-1", "-m", "m"}},
		{"opencode", NewOpenCode(cfg), "opencode", []string{"--session", "ext-1", "--model", "m"}},
		{"agy", NewAntigravity(cfg), "agy", []string{"--conversation", "ext-1", "--model", "m"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.resumer.InteractiveResume("ext-1", "m")
			if got.Binary != c.binary || !reflect.DeepEqual(got.Args, c.args) {
				t.Fatalf("got %s %v, want %s %v", got.Binary, got.Args, c.binary, c.args)
			}
			if got.Env["K"] != "v" {
				t.Fatalf("configured env not passed: %v", got.Env)
			}
		})
	}
}

func TestInteractiveResumeOmitsAnEmptyModelAndHonoursTheBinary(t *testing.T) {
	got := NewClaude(config.AgentConfig{Binary: "/opt/claude"}).InteractiveResume("ext-1", "")
	if got.Binary != "/opt/claude" || !reflect.DeepEqual(got.Args, []string{"--resume", "ext-1"}) {
		t.Fatalf("got %s %v", got.Binary, got.Args)
	}
}

func TestMockIsAnInteractiveResumer(t *testing.T) {
	var a AgentAdapter = NewMock("claude", "p", nil)
	r, ok := a.(InteractiveResumer)
	if !ok {
		t.Fatal("mock should implement InteractiveResumer for tests")
	}
	if got := r.InteractiveResume("ext-1", ""); got.Binary == "" {
		t.Fatalf("got %+v", got)
	}
}
