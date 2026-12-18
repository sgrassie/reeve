package config

import (
	"os"
	"path/filepath"
	"testing"
)

// An empty token file must be replaced, never returned: the API server treats
// an empty token as "authentication disabled".
func TestLoadOrCreateAPITokenReplacesEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.token")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d := DaemonConfig{APITokenPath: path}

	tok, err := d.LoadOrCreateAPIToken()
	if err != nil {
		t.Fatalf("LoadOrCreateAPIToken: %v", err)
	}
	if tok == "" {
		t.Fatal("got an empty token for an empty token file")
	}
	again, err := d.LoadOrCreateAPIToken()
	if err != nil || again != tok {
		t.Fatalf("second call = %q, %v; want %q", again, err, tok)
	}
}
