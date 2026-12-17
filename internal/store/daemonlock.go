package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// AcquireDaemonLock takes an exclusive, non-blocking advisory lock on
// `<dbPath>.lock`, marking this process as the daemon that owns the database.
// It returns acquired == false with a nil error when another process already
// holds the lock. The lock lasts until release is called or the process exits.
// release is always non-nil and safe to call more than once, even when the
// lock was not acquired. An in-memory database always acquires.
func AcquireDaemonLock(dbPath string) (release func(), acquired bool, err error) {
	noop := func() {}
	if dbPath == ":memory:" {
		return noop, true, nil
	}
	lockPath := dbPath + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return noop, false, fmt.Errorf("create daemon lock directory: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return noop, false, fmt.Errorf("open daemon lock %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return noop, false, nil
		}
		return noop, false, fmt.Errorf("lock %s: %w", lockPath, err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}, true, nil
}
