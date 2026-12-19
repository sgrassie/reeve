package tunnel

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as a fake ssh. With FAKE_SSH set it parses the
// -L forward, prints the token like `reeve token`, forwards TCP until its
// stdin closes (like the remote `cat`), then exits.
func TestMain(m *testing.M) {
	if mode := os.Getenv("FAKE_SSH"); mode != "" {
		os.Exit(fakeSSH(mode, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func fakeSSH(mode string, args []string) int {
	if mode == "token-then-exit" {
		// A token written just before exiting: it must be read before ssh is
		// reaped, since Wait closes the stdout pipe.
		fmt.Println(strings.Repeat("t", 64))
		fmt.Fprintln(os.Stderr, "remote reeve exited")
		return 1
	}
	if mode == "fail" {
		fmt.Fprintln(os.Stderr, "ssh: connect to host nowhere port 22: Connection refused")
		return 255
	}
	var spec string
	for i, a := range args {
		if a == "-L" && i+1 < len(args) {
			spec = args[i+1]
		}
	}
	parts := strings.Split(spec, ":") // 127.0.0.1:LP:127.0.0.1:RP
	if len(parts) != 4 {
		fmt.Fprintln(os.Stderr, "bad -L", spec)
		return 2
	}
	ln, err := net.Listen("tcp", parts[0]+":"+parts[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 255
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r, err := net.Dial("tcp", parts[2]+":"+parts[3])
				if err != nil {
					return
				}
				defer r.Close()
				go io.Copy(r, c)
				io.Copy(c, r)
			}()
		}
	}()
	fmt.Println(os.Getenv("FAKE_SSH_TOKEN"))
	_, _ = io.Copy(io.Discard, os.Stdin) // the remote `exec cat`
	return 0
}

func fakeDaemon(t *testing.T, token string) int {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"status":"ok"}`)
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().(*net.TCPAddr).Port
}

func fakeOptions(t *testing.T, mode, token string, remotePort int) Options {
	t.Setenv("FAKE_SSH", mode)
	t.Setenv("FAKE_SSH_TOKEN", token)
	// Race-built binaries sleep 1 s on exit by default; the fake ssh is one.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	return Options{Target: "me@box", RemotePort: remotePort, SSH: os.Args[0], ReadyTimeout: 5 * time.Second, Stderr: io.Discard}
}

func TestSSHArgs(t *testing.T) {
	o := Options{Target: "me@box", RemotePort: 7420, RemoteReeve: "~/bin/reeve", SSHArgs: []string{"-p", "2222"}}
	got := o.sshArgs(51234)
	want := []string{
		"-o", "ExitOnForwardFailure=yes",
		"-o", "ServerAliveInterval=30",
		"-L", "127.0.0.1:51234:127.0.0.1:7420",
		"-p", "2222",
		"me@box", "--", "~/bin/reeve token && exec cat",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestOptionsRejectAnOptionLookingTarget(t *testing.T) {
	if _, err := Open(context.Background(), Options{Target: "-oProxyCommand=evil"}); err == nil {
		t.Fatal("a target starting with - must be refused")
	}
}

func TestOpenForwardsAndAuthenticates(t *testing.T) {
	token := "secret-token"
	tun, err := Open(context.Background(), fakeOptions(t, "ok", token, fakeDaemon(t, token)))
	if err != nil {
		t.Fatal(err)
	}
	if tun.Token != token || !strings.HasPrefix(tun.URL, "http://127.0.0.1:") {
		t.Fatalf("tunnel = %+v", tun)
	}
	req, _ := http.NewRequest(http.MethodGet, tun.URL+"/api/v1/health", nil)
	req.Header.Set("Authorization", "Bearer "+tun.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health through tunnel: %d", resp.StatusCode)
	}

	// Closing stdin alone must end ssh (it is what happens if reeve is
	// killed), well before Close would fall back to SIGTERM.
	start := time.Now()
	if err := tun.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if took := time.Since(start); took >= closeGrace {
		t.Fatalf("ssh only stopped after a signal (%s); stdin EOF should end it", took)
	}
	select {
	case <-tun.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("ssh still running after Close")
	}
	if _, err := net.DialTimeout("tcp", strings.TrimPrefix(tun.URL, "http://"), time.Second); err == nil {
		t.Fatal("forwarded port still open after Close")
	}
}

func TestOpenReportsAnSSHFailure(t *testing.T) {
	_, err := Open(context.Background(), fakeOptions(t, "fail", "", 1))
	if err == nil || !strings.Contains(err.Error(), "Connection refused") {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenFailsWhenTheRemoteDaemonIsNotRunning(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closedPort := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	o := fakeOptions(t, "ok", "tok", closedPort)
	o.ReadyTimeout = 1500 * time.Millisecond
	start := time.Now()
	_, err := Open(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "reeve daemon") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("did not honour ReadyTimeout")
	}
}

func TestOpenFailsWithoutAToken(t *testing.T) {
	_, err := Open(context.Background(), fakeOptions(t, "ok", "", fakeDaemon(t, "x")))
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenReadsAllOutputBeforeReapingSSH(t *testing.T) {
	o := fakeOptions(t, "token-then-exit", "", fakeDaemon(t, "x"))
	for i := 0; i < 100; i++ {
		_, err := Open(context.Background(), o)
		if err == nil || !strings.Contains(err.Error(), "ssh to me@box ended: remote reeve exited") {
			t.Fatalf("run %d: err = %v, want ssh's exit reported", i, err)
		}
	}
}

func TestOpenRejectsPortsOutOfRange(t *testing.T) {
	for _, o := range []Options{
		{Target: "box", RemotePort: -1},
		{Target: "box", RemotePort: 65536},
		{Target: "box", LocalPort: -5},
		{Target: "box", LocalPort: 65536},
	} {
		o.SSH = "/nonexistent/ssh" // must fail before starting ssh
		if _, err := Open(context.Background(), o); err == nil || !strings.Contains(err.Error(), "port") {
			t.Errorf("%+v: err = %v, want a port error", o, err)
		}
	}
}
