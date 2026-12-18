package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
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
	f, err := os.OpenFile(d.TokenPath(), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read api token: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat api token: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("read api token: %s is not a regular file", d.TokenPath())
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", fmt.Errorf("read api token: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// LoadOrCreateAPIToken returns the daemon API token, generating and writing a
// new random token (mode 0600) when none exists. Creation uses O_CREATE|O_EXCL
// so concurrent startups cannot overwrite each other's token.
func (d DaemonConfig) LoadOrCreateAPIToken() (string, error) {
	if tok, err := d.ReadAPIToken(); err != nil || tok != "" {
		return tok, err
	}
	path := d.TokenPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create token dir: %w", err)
	}
	// An empty token must never be returned: the API server treats it as
	// "authentication disabled". Two attempts cover a stale empty file left
	// by an interrupted earlier start.
	for attempt := 0; attempt < 2; attempt++ {
		tok, err := d.createAPIToken(path)
		if err == nil {
			return tok, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		// Another start-up created the file; give it a moment to write.
		for i := 0; i < 25; i++ {
			tok, err := d.ReadAPIToken()
			if err != nil || tok != "" {
				return tok, err
			}
			time.Sleep(20 * time.Millisecond)
		}
		// Still empty: the file is stale, so replace it.
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("remove empty api token: %w", err)
		}
	}
	return "", fmt.Errorf("api token file %s stayed empty", path)
}

// createAPIToken writes a new random token with O_CREATE|O_EXCL. It returns an
// error wrapping os.ErrExist when the file is already there.
func (d DaemonConfig) createAPIToken(path string) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate api token: %w", err)
	}
	tok := hex.EncodeToString(buf)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", fmt.Errorf("write api token: %w", err)
	}
	_, writeErr := f.Write([]byte(tok + "\n"))
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("write api token: %w", writeErr)
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close api token: %w", closeErr)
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
