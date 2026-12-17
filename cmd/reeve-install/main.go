// reeve-install is the local upgrade helper invoked by install.sh.
package main

import (
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
)

const mainPackage = "github.com/stuart/reeve/cmd/reeve"

func main() {
	if len(os.Args) != 7 {
		fmt.Fprintln(os.Stderr, "Run install.sh to install Reeve.")
		os.Exit(1)
	}
	if err := os.Chdir(os.Args[6]); err != nil {
		fmt.Fprintf(os.Stderr, "install: %v\n", err)
		os.Exit(1)
	}
	if err := install(os.Args[1], os.Args[2], os.Args[3], os.Args[4], os.Args[5]); err != nil {
		fmt.Fprintf(os.Stderr, "install: %v\n", err)
		os.Exit(1)
	}
}

func install(build, destination, mode, scope, checkout string) error {
	target, err := resolveTarget(destination)
	if err != nil {
		return err
	}
	lock, err := os.Open(filepath.Dir(target))
	if err != nil {
		return fmt.Errorf("open install lock: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("lock %s for installation: %w", target, err)
	}

	if st, err := os.Stat(target); err == nil {
		if !st.Mode().IsRegular() || !isReeve(target) {
			return fmt.Errorf("refusing to replace %s because it is not a Reeve executable", target)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	stage, err := os.MkdirTemp(filepath.Dir(target), ".reeve-install-")
	if err != nil {
		return fmt.Errorf("prepare binary directory: %w", err)
	}
	keepStage := false
	defer func() {
		if !keepStage {
			_ = os.RemoveAll(stage)
		}
	}()
	next := filepath.Join(stage, "next")
	previous := filepath.Join(stage, "previous")
	if err := copyBinary(build, next); err != nil {
		return fmt.Errorf("stage new binary: %w", err)
	}
	hasPrevious := true
	if err := os.Link(target, previous); errors.Is(err, os.ErrNotExist) {
		hasPrevious = false
	} else if err != nil {
		return fmt.Errorf("preserve installed binary: %w", err)
	}

	var old *server
	if mode != "--no-restart" {
		old, err = findServer(target, scope, checkout)
		if err != nil {
			return err
		}
	}

	// Finish the stop/replace/start transaction even if the invoking shell is
	// interrupted. The old process can no longer be left alone after SIGTERM.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)

	priorLaunch := ""
	if old != nil {
		priorLaunch = old.executable
		if old.executable == target {
			priorLaunch = target
		} else if old.transient {
			priorLaunch = filepath.Join(stage, "reeve")
			if err := copyBinary(old.image, priorLaunch); err != nil {
				return fmt.Errorf("preserve running binary for rollback: %w", err)
			}
		}
		if err := old.checkIdle(); err != nil {
			return fmt.Errorf("cannot safely restart server (PID %d): %w; use --no-restart to install only", old.pid, err)
		}
		fmt.Printf("Stopping Reeve server (PID %d)\n", old.pid)
		if err := old.stop(); err != nil {
			return err
		}
	}

	relaunchOld := func() error {
		if priorLaunch == "" {
			return nil
		}
		if old.transient {
			keepStage = true
		}
		if err := old.launch(priorLaunch); err != nil {
			return fmt.Errorf("previous server failed to start: %w", err)
		}
		fmt.Println("Restarted the previous Reeve server")
		return nil
	}
	if err := os.Rename(next, target); err != nil {
		return errors.Join(fmt.Errorf("install %s: %w", target, err), relaunchOld())
	}

	replacement := old
	if replacement == nil && mode == "--start" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		replacement = &server{dir: cwd, subcommand: "daemon"}
	}
	if replacement != nil {
		if err := replacement.launch(target); err != nil {
			var restoreErr error
			if hasPrevious {
				restoreErr = os.Rename(previous, target)
			} else {
				restoreErr = os.Remove(target)
			}
			if restoreErr != nil {
				keepStage = true
				return errors.Join(err, fmt.Errorf("restore prior installation: %w (staged files at %s)", restoreErr, stage))
			}
			return errors.Join(fmt.Errorf("new server failed to start; rolled back installation: %w", err), relaunchOld())
		}
	}
	fmt.Printf("Installed %s\n", target)
	return nil
}

func resolveTarget(destination string) (string, error) {
	abs, err := filepath.Abs(destination)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
		return "", fmt.Errorf("create binary directory: %w", err)
	}
	path, err := filepath.EvalSymlinks(abs)
	if err == nil {
		return path, nil
	}
	if _, statErr := os.Lstat(abs); !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("resolve %s: %w", abs, err)
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(abs)), nil
}

func isReeve(path string) bool {
	info, err := buildinfo.ReadFile(path)
	return err == nil && info.Path == mainPackage
}

func copyBinary(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0755)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if err == nil {
		err = dst.Sync()
	}
	return errors.Join(err, dst.Close())
}
