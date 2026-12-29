package docker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// servePipe answers one request for each response, over one connection.
func servePipe(t *testing.T, name string, responses ...string) <-chan []string {
	t.Helper()
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateNamedPipe(path, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED, windows.PIPE_TYPE_BYTE, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), name)
	got := make(chan []string, 1)
	go func() {
		defer f.Close()
		var seen []string
		defer func() { got <- seen }()
		r := bufio.NewReader(f) // waits until a client writes
		for _, body := range responses {
			req, err := http.ReadRequest(r)
			if err != nil {
				seen = append(seen, err.Error())
				return
			}
			seen = append(seen, req.Method+" "+req.URL.RequestURI())
			fmt.Fprintf(f, "HTTP/1.1 200 OK\r\nApi-Version: 1.45\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
		}
	}()
	return got
}

func TestNamedPipe(t *testing.T) {
	name := fmt.Sprintf(`\\.\pipe\porthook-test-%d`, os.Getpid())
	c := client("", map[string]string{"DOCKER_HOST": fmt.Sprintf("npipe:////./pipe/porthook-test-%d", os.Getpid())})
	if _, err := c.Containers(t.Context()); !errors.Is(err, ErrNotRunning) {
		t.Errorf("no pipe: %v", err)
	}
	h := servePipe(t, name, "", `[{"Id":"abc"}]`)
	got, err := c.Containers(t.Context())
	if err != nil || len(got) != 1 || got[0].ID != "abc" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if seen := <-h; len(seen) != 2 || seen[1] != "GET /v1.45/containers/json" {
		t.Errorf("requests: %q", seen)
	}
}

func TestHangingPipeRespectsContext(t *testing.T) {
	name := fmt.Sprintf("porthook-hang-%d", os.Getpid())
	path, err := windows.UTF16PtrFromString(pipePrefix + name)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateNamedPipe(path, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED, windows.PIPE_TYPE_BYTE, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windows.CloseHandle(h) }() // it never answers
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = client("", map[string]string{"DOCKER_HOST": "npipe:////./pipe/" + name}).Containers(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}

func TestLocalPath(t *testing.T) {
	for host, want := range map[string]string{
		"npipe:////./pipe/docker_engine": defaultSocket,
		`npipe://\\.\pipe\x`:             `\\.\pipe\x`,
		"npipe:////server/pipe/x":        "",
		"npipe:////./pipe/":              "",
		"tcp://localhost:2375":           "",
	} {
		if got, ok := localPath(host); ok != (want != "") || ok && got != want {
			t.Errorf("%s: got %q, %v", host, got, ok)
		}
	}
}
