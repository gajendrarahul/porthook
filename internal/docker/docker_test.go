package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// serve runs a fake daemon on a Unix socket.
func serve(t *testing.T, h http.HandlerFunc) (socket string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "ph") // t.TempDir can exceed the socket path limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket = filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	_ = srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return socket
}

func client(home string, env map[string]string) *Client {
	return New(func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		func() (string, error) { return home, nil })
}

func at(socket string) *Client {
	return client("", map[string]string{"DOCKER_HOST": "unix://" + socket})
}

func daemon(requests *[]string, answer http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		*requests = append(*requests, r.Method+" "+r.URL.RequestURI())
		if r.URL.Path == "/_ping" {
			w.Header().Set("Api-Version", "1.45")
			return
		}
		answer(w, r)
	}
}

func TestContainers(t *testing.T) {
	var requests []string
	socket := serve(t, daemon(&requests, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[{"Id":"abc","Names":["/db"],"Image":"mysql","Labels":{"k":"v"},
			"Ports":[{"IP":"0.0.0.0","PrivatePort":3306,"PublicPort":3307,"Type":"tcp"},{"PrivatePort":33060,"Type":"tcp"}]}]`)
	}))
	got, err := at(socket).Containers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "abc" || len(got[0].Ports) != 2 || got[0].Ports[0].PublicPort != 3307 || got[0].Labels["k"] != "v" {
		t.Errorf("got %+v", got)
	}
	if want := "GET /v1.45/containers/json"; requests[1] != want {
		t.Errorf("request = %q, want %q", requests[1], want)
	}
}

func TestStop(t *testing.T) {
	var requests []string
	status := http.StatusNoContent
	socket := serve(t, daemon(&requests, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		if status == http.StatusNotFound {
			fmt.Fprint(w, `{"message":"No such container"}`)
		}
	}))
	for _, tt := range []struct {
		status  int
		timeout time.Duration
		query   string
		wantErr string
	}{
		{http.StatusNoContent, 1500 * time.Millisecond, "t=2", ""},
		{http.StatusNoContent, 0, "t=0", ""},
		{http.StatusNotModified, time.Second, "t=1", ""}, // already stopped
		{http.StatusNotFound, time.Second, "t=1", "No such container"},
	} {
		requests, status = nil, tt.status
		err := at(socket).Stop(t.Context(), "a/b", tt.timeout)
		if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
			t.Errorf("status %d: got %v", tt.status, err)
		}
		if want := "POST /v1.45/containers/a%2Fb/stop?" + tt.query; requests[1] != want {
			t.Errorf("request = %q, want %q", requests[1], want)
		}
	}
}

func TestUnavailable(t *testing.T) {
	dir := t.TempDir()
	if _, err := at(filepath.Join(dir, "none")).Containers(t.Context()); !errors.Is(err, ErrNotRunning) {
		t.Errorf("missing socket: %v", err)
	}

	stale := filepath.Join(dir, "s")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: stale})
	if err != nil {
		t.Skip(err) // the path may be too long
	}
	l.SetUnlinkOnClose(false)
	_ = l.Close()
	if _, err := at(stale).Containers(t.Context()); !errors.Is(err, ErrNotRunning) {
		t.Errorf("stale socket: %v", err)
	}

	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		if err := os.Chmod(stale, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := at(stale).Containers(t.Context()); !errors.Is(err, ErrPermission) {
			t.Errorf("forbidden socket: %v", err)
		}
	}
}

func TestNotDocker(t *testing.T) {
	socket := serve(t, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Api-Version", "1.45/../x") })
	if _, err := at(socket).Containers(t.Context()); err == nil {
		t.Error("expected an error")
	}
}

func TestHangingDaemonRespectsContext(t *testing.T) {
	socket := serve(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := at(socket).Containers(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}

func TestSocket(t *testing.T) {
	home := t.TempDir()
	write := func(path, contents string) {
		path = filepath.Join(home, ".docker", path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	addContext := func(name, host string) {
		sum := sha256.Sum256([]byte(name))
		write("contexts/meta/"+hex.EncodeToString(sum[:])+"/meta.json", `{"Endpoints":{"docker":{"Host":"`+host+`"}}}`)
	}
	check := func(name string, env map[string]string, path string, explicit bool, wantErr error) {
		t.Helper()
		gotPath, gotExplicit, err := client(home, env).socket()
		if !errors.Is(err, wantErr) || err == nil && (gotPath != path || gotExplicit != explicit) {
			t.Errorf("%s: got %q, %v, %v", name, gotPath, gotExplicit, err)
		}
	}
	check("nothing configured", nil, defaultSocket, false, nil)
	addContext("mine", "unix:///mine.sock")
	addContext("far", "ssh://me@far")
	write("config.json", `{"currentContext":"mine"}`)
	check("current context", nil, "/mine.sock", true, nil)
	check("default context", map[string]string{"DOCKER_CONTEXT": "default"}, defaultSocket, false, nil)
	check("remote context", map[string]string{"DOCKER_CONTEXT": "far"}, "", true, ErrEndpoint)
	check("unknown context", map[string]string{"DOCKER_CONTEXT": "nope"}, "", true, os.ErrNotExist)
	check("host wins", map[string]string{"DOCKER_HOST": "unix:///h.sock", "DOCKER_CONTEXT": "far"}, "/h.sock", true, nil)
	check("remote host", map[string]string{"DOCKER_HOST": "tcp://u:secret@h:2375"}, "", true, ErrEndpoint)
}
