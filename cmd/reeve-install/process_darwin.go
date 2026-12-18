package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func processes(target string) ([]int, error) {
	fields, err := lsof("-a", "-u", strconv.Itoa(os.Geteuid()), "-c", "reeve",
		"-c", filepath.Base(target), "-d", "cwd", "-Fp")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, field := range fields {
		if value, ok := strings.CutPrefix(field, "p"); ok {
			pid, err := strconv.Atoi(value)
			if err != nil {
				return nil, err
			}
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func inspect(pid int) (*server, error) {
	id, err := processID(pid)
	if err != nil {
		return nil, err
	}
	procargs, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return nil, err
	}
	// KERN_PROCARGS2 starts with argc and the executable path, then argv
	// after NUL padding. Only inspect argv, without reading environment values.
	if len(procargs) < 4 || binary.NativeEndian.Uint32(procargs[:4]) < 2 {
		return nil, nil
	}
	path, tail, ok := bytes.Cut(procargs[4:], []byte{0})
	if !ok {
		return nil, nil
	}
	_, tail, ok = bytes.Cut(bytes.TrimLeft(tail, "\x00"), []byte{0})
	if !ok {
		return nil, nil
	}
	subcommand, _, _ := bytes.Cut(tail, []byte{0})
	if !standalone(string(subcommand)) {
		return nil, nil
	}
	fields, err := lsof("-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-F0n")
	if err != nil {
		return nil, err
	}
	for _, field := range fields {
		if cwd, ok := strings.CutPrefix(field, "n"); ok {
			image := string(path)
			if !filepath.IsAbs(image) {
				image = filepath.Join(cwd, image)
			}
			executable, err := filepath.EvalSymlinks(image)
			if err != nil {
				return nil, err
			}
			return &server{
				pid: pid, id: id, executable: executable, image: executable,
				dir: cwd, subcommand: string(subcommand),
			}, nil
		}
	}
	return nil, os.ErrNotExist
}

func processID(pid int) (string, error) {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if errors.Is(err, syscall.ENOMEM) || errors.Is(err, syscall.ESRCH) {
		return "", os.ErrNotExist
	}
	if err != nil {
		return "", err
	}
	if len(processes) != 1 {
		return "", os.ErrNotExist
	}
	info := processes[0]
	// SZOMB is the Darwin process state for an exited but unreaped child.
	if info.Proc.P_pid != int32(pid) || info.Eproc.Ucred.Uid != uint32(os.Geteuid()) || info.Proc.P_stat == 5 {
		return "", os.ErrNotExist
	}
	born := info.Proc.P_starttime
	return fmt.Sprintf("%d.%06d", born.Sec, born.Usec), nil
}

func listenerPorts(pid int) ([]string, error) {
	fields, err := lsof("-a", "-p", strconv.Itoa(pid), "-iTCP", "-sTCP:LISTEN", "-F0n")
	if err != nil {
		return nil, err
	}
	var ports []string
	for _, field := range fields {
		if endpoint, ok := strings.CutPrefix(field, "n"); ok {
			port := endpoint[strings.LastIndexByte(endpoint, ':')+1:]
			if _, err := strconv.ParseUint(port, 10, 16); err != nil {
				return nil, fmt.Errorf("read server port from lsof: %w", err)
			}
			ports = append(ports, port)
		}
	}
	return ports, nil
}

func lsof(args ...string) ([]string, error) {
	// -w suppresses warnings such as an unreachable network mount, which would
	// otherwise make an empty selection look like a failure.
	cmd := exec.Command("/usr/sbin/lsof", append([]string{"-nPw"}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		// lsof exits 1 for a selection with no matches.
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(exit.Stderr) != 0 {
			return nil, fmt.Errorf("inspect processes with lsof: %w", err)
		}
	}
	var fields []string
	for _, record := range bytes.Split(out, []byte{0}) {
		for _, line := range bytes.Split(bytes.TrimPrefix(record, []byte{'\n'}), []byte{'\n'}) {
			if len(line) != 0 {
				fields = append(fields, string(line))
			}
		}
	}
	return fields, nil
}
