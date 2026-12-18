package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func processes(_ string) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err == nil {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func inspect(pid int) (*server, error) {
	dir := fmt.Sprintf("/proc/%d", pid)
	st, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if int(st.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return nil, nil
	}
	rawArgs, err := os.ReadFile(filepath.Join(dir, "cmdline"))
	if err != nil {
		return nil, err
	}
	args := strings.Split(string(rawArgs), "\x00")
	if len(args) < 2 || !standalone(args[1]) {
		return nil, nil
	}
	image := filepath.Join(dir, "exe")
	executable, err := os.Readlink(image)
	if err != nil {
		return nil, err
	}
	cwd, err := os.Readlink(filepath.Join(dir, "cwd"))
	if err != nil {
		return nil, err
	}
	id, err := processID(pid)
	if err != nil {
		return nil, err
	}
	return &server{
		pid: pid, id: id, dir: cwd, subcommand: args[1], image: image,
		executable: strings.TrimSuffix(executable, " (deleted)"),
	}, nil
}

func processID(pid int) (string, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return "", os.ErrNotExist
		}
		return "", err
	}
	// The parenthesised command can itself contain spaces and parentheses.
	// The state and start time are fields 3 and 22, respectively.
	fields := strings.Fields(string(raw[strings.LastIndexByte(string(raw), ')')+1:]))
	if len(fields) < 20 {
		return "", errors.New("incomplete process status")
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return "", os.ErrNotExist
	}
	return fields[19], nil
}

func listenerPorts(pid int) ([]string, error) {
	base := fmt.Sprintf("/proc/%d", pid)
	dir := filepath.Join(base, "fd")
	fds, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	sockets := make(map[string]bool)
	for _, fd := range fds {
		dest, err := os.Readlink(filepath.Join(dir, fd.Name()))
		if err == nil {
			if inode, ok := strings.CutPrefix(dest, "socket:["); ok {
				sockets[strings.TrimSuffix(inode, "]")] = true
			}
		}
	}
	var ports []string
	for _, file := range []string{"tcp", "tcp6"} {
		f, err := os.Open(filepath.Join(base, "net", file))
		if errors.Is(err, os.ErrNotExist) && file == "tcp6" {
			continue // The kernel may have IPv6 disabled.
		}
		if err != nil {
			return nil, err
		}
		lines := bufio.NewScanner(f)
		for lines.Scan() {
			fields := strings.Fields(lines.Text())
			if len(fields) > 9 && fields[3] == "0A" && sockets[fields[9]] {
				_, hexPort, _ := strings.Cut(fields[1], ":")
				port, err := strconv.ParseUint(hexPort, 16, 16)
				if err != nil {
					_ = f.Close()
					return nil, err
				}
				ports = append(ports, strconv.FormatUint(port, 10))
			}
		}
		_ = f.Close()
		if err := lines.Err(); err != nil {
			return nil, err
		}
	}
	return ports, nil
}
