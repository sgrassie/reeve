package store

import (
	"path/filepath"
	"testing"
)

func TestAcquireDaemonLockExcludesSecondHolder(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "reeve.db")

	release1, ok, err := AcquireDaemonLock(dbPath)
	if err != nil || !ok {
		t.Fatalf("first acquire: acquired=%v err=%v", ok, err)
	}

	// flock is per open file description, so a second open in this process
	// contends exactly like another daemon would.
	release2, ok, err := AcquireDaemonLock(dbPath)
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	if ok {
		release2()
		release1()
		t.Fatal("second acquire succeeded while the first still holds the lock")
	}
	release2() // no-op when not acquired

	release1()
	release3, ok, err := AcquireDaemonLock(dbPath)
	if err != nil || !ok {
		t.Fatalf("acquire after release: acquired=%v err=%v", ok, err)
	}
	release3()
	release3() // safe to call twice
}

func TestAcquireDaemonLockMemoryAlwaysAcquires(t *testing.T) {
	for i := 0; i < 2; i++ {
		release, ok, err := AcquireDaemonLock(":memory:")
		if err != nil || !ok {
			t.Fatalf("acquire %d: acquired=%v err=%v", i, ok, err)
		}
		defer release()
	}
}
