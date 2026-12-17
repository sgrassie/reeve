package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// TokenPath returns the path of the daemon API token file, kept next to the
// SQLite database in the state directory.
func (d DaemonConfig) TokenPath() string {
	if d.APITokenPath != "" {
		return expandHome(d.APITokenPath)
	}
	dir := filepath.Dir(d.DBPath)
	if d.DBPath == "" || d.DBPath == ":memory:" {
		dir = "."
	}
	return filepath.Join(dir, "daemon.token")
}

// ReadAPIToken reads the daemon API token. It returns an empty string without
// error when the token file does not exist yet.
func (d DaemonConfig) ReadAPIToken() (string, error) {
	b, err := os.ReadFile(d.TokenPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read api token: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// LoadOrCreateAPIToken returns the daemon API token, generating and writing a
// new random token (mode 0600) when none exists.
func (d DaemonConfig) LoadOrCreateAPIToken() (string, error) {
	if tok, err := d.ReadAPIToken(); err != nil || tok != "" {
		return tok, err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate api token: %w", err)
	}
	tok := hex.EncodeToString(buf)
	path := d.TokenPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create token dir: %w", err)
	}
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write api token: %w", err)
	}
	return tok, nil
}

// ListenIsLoopback reports whether the daemon listen address binds only to a
// loopback interface.
func (d DaemonConfig) ListenIsLoopback() bool {
	host, _, err := net.SplitHostPort(d.Listen)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
