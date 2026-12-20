package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGitHubSettingsComeFromTheGlobalConfigOnly(t *testing.T) {
	def := Default().GitHub
	if def.GH != "gh" || def.PollInterval() != 2*time.Minute {
		t.Fatalf("defaults = %+v (%s)", def, def.PollInterval())
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[github]\ngh = \"/opt/bin/gh\"\npoll_interval = \"45s\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFiles(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitHub.GH != "/opt/bin/gh" || cfg.GitHub.PollInterval() != 45*time.Second {
		t.Fatalf("github = %+v", cfg.GitHub)
	}

	project := Default()
	if err := overlayProjectFile(project, path); err != nil {
		t.Fatal(err)
	}
	if project.GitHub.GH != "gh" || project.GitHub.Poll != "" {
		t.Fatalf("project config set github: %+v", project.GitHub)
	}

	bad := Default()
	bad.GitHub.Poll = "5s"
	if err := bad.Validate(); err == nil {
		t.Fatal("accepted a poll interval under 30s")
	}
	bad.GitHub.Poll = "soon"
	if err := bad.Validate(); err == nil {
		t.Fatal("accepted a bad duration")
	}
}
