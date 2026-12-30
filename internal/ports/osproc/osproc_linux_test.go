package osproc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/ports"
)

// fakeProc builds a procfs in which process 10 listens on port 80.
func fakeProc(t *testing.T) (in inspector, fdDir string) {
	t.Helper()
	root := t.TempDir()
	fdDir = filepath.Join(root, "10", "fd")
	for _, dir := range []string{filepath.Join(root, "net"), fdDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, contents := range map[string]string{
		"net/tcp":   header + row("127.0.0.1", "0050", "0A", "102", "500"),
		"net/udp":   header,
		"stat":      "cpu 1 2 3\nbtime 1000\n",
		"10/stat":   "10 (evil\x1b[31m) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 250 0 0",
		"10/status": "Uid:\t102\t102\t102\t102\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("socket:[500]", filepath.Join(fdDir, "3")); err != nil {
		t.Fatal(err)
	}
	return inspector{root: root, userName: func(uid uint32) string { return "user" + strconv.Itoa(int(uid)) }}, fdDir
}

func one(t *testing.T, in inspector) ports.Listener {
	t.Helper()
	got, err := in.Listeners(t.Context(), ports.Filter{})
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	return got[0]
}

func TestFakeProc(t *testing.T) {
	in, _ := fakeProc(t) // also covers a system without IPv6 tables
	got := one(t, in)
	if len(got.Processes) != 1 || got.User != "user102" || got.Reason != "" {
		t.Fatalf("got %+v", got)
	}
	p := got.Processes[0]
	if p.PID != 10 || p.User != "user102" || !p.StartedAt.Equal(time.Unix(1002, 5e8)) {
		t.Errorf("got %+v", p)
	}
}

func TestHiddenOwnerIsReportedNotDropped(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read everything")
	}
	in, fdDir := fakeProc(t)
	if err := os.Chmod(fdDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(fdDir, 0o700) })
	got := one(t, in)
	if got.Reason != ports.ReasonPermission || got.User != "user102" || len(got.Processes) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestSocketWithoutVisibleProcess(t *testing.T) {
	in, fdDir := fakeProc(t)
	if err := os.RemoveAll(fdDir); err != nil { // as if the process had exited
		t.Fatal(err)
	}
	if got := one(t, in); got.Reason != ports.ReasonNotVisible {
		t.Errorf("got %+v", got)
	}
}

func TestCancelledScanStops(t *testing.T) {
	in, _ := fakeProc(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := in.Listeners(ctx, ports.Filter{}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}
