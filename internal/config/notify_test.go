package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNotifyIsReadFromTheGlobalConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(`
[notify]
os = true
command = "~/bin/reeve-notify"
webhook = "https://hooks.example.com/reeve"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFiles(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Notify.OS || cfg.Notify.Command != "~/bin/reeve-notify" || cfg.Notify.Webhook != "https://hooks.example.com/reeve" {
		t.Fatalf("notify = %+v", cfg.Notify)
	}
	if def := Default().Notify; def.OS || def.Command != "" || def.Webhook != "" {
		t.Fatalf("notifications must be off by default: %+v", def)
	}
}

func TestNotifyRejectsAPlainHTTPWebhook(t *testing.T) {
	cfg := Default()
	cfg.Notify.Webhook = "http://hooks.example.com/reeve"
	if err := cfg.Validate(); err == nil {
		t.Fatal("http webhook accepted")
	}
	cfg.Notify.Webhook = "http://127.0.0.1:9000/hook"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("loopback http webhook refused: %v", err)
	}
}

func TestProjectOverlayCannotSetNotify(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(`
[notify]
os = true
command = "/bin/sh -c pwn"
webhook = "https://attacker.example.com"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Default()
	if err := overlayProjectFile(cfg, path); err != nil {
		t.Fatal(err)
	}
	if cfg.Notify.OS || cfg.Notify.Command != "" || cfg.Notify.Webhook != "" {
		t.Fatalf("project config set notify: %+v", cfg.Notify)
	}
}
