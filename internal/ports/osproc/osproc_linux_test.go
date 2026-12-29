package osproc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/ports"
)

const helperEnv = "PORTHOOK_TEST_HELPER"

// TestMain lets the test binary act as the processes that tests inspect.
func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "":
		os.Exit(m.Run())
	case "listen":
		helperListen()
	case "stubborn":
		signal.Ignore(syscall.SIGTERM)
		helperListen()
	case "hold":
		waitForParent()
	}
}

type helperPorts struct{ TCP4, TCP6, UDP4, UDP6, Shared uint16 }

// helperListen opens sockets, shares one with a child, reports their ports and
// waits until its standard input closes.
func helperListen() {
	var out helperPorts
	tcp := func(network, addr string) (net.Listener, uint16) {
		l, err := net.Listen(network, addr)
		if err != nil {
			return nil, 0
		}
		return l, uint16(l.Addr().(*net.TCPAddr).Port)
	}
	udp := func(network, addr string) uint16 {
		c, err := net.ListenPacket(network, addr)
		if err != nil {
			return 0
		}
		return uint16(c.LocalAddr().(*net.UDPAddr).Port)
	}
	_, out.TCP4 = tcp("tcp4", "127.0.0.1:0")
	_, out.TCP6 = tcp("tcp6", "[::1]:0")
	out.UDP4 = udp("udp4", "127.0.0.1:0")
	out.UDP6 = udp("udp6", "[::1]:0")

	shared, port := tcp("tcp4", "127.0.0.1:0")
	out.Shared = port
	file, err := shared.(*net.TCPListener).File()
	if err != nil {
		panic(err)
	}
	child := exec.Command(os.Args[0])
	child.Env = append(os.Environ(), helperEnv+"=hold")
	child.ExtraFiles = []*os.File{file}
	stdin, err := child.StdinPipe() // closes, ending the child, when we exit
	if err != nil {
		panic(err)
	}
	if err := child.Start(); err != nil {
		panic(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		panic(err)
	}
	waitForParent()
	_ = stdin.Close()
	_ = child.Wait()
}

func waitForParent() {
	_, _ = bufio.NewReader(os.Stdin).ReadByte()
}

func startHelper(t *testing.T) (pid int, p helperPorts) {
	t.Helper()
	return startHelperMode(t, "listen")
}

func startHelperMode(t *testing.T, mode string) (pid int, p helperPorts) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperEnv+"="+mode)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	if err := json.NewDecoder(stdout).Decode(&p); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid, p
}

func scanPort(t *testing.T, port uint16) ports.Listener {
	t.Helper()
	got, err := ports.Service{System: New()}.Scan(t.Context(), ports.Filter{Ports: []uint16{port}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Listeners) != 1 {
		t.Fatalf("port %d: got %+v", port, got)
	}
	return got.Listeners[0]
}

func TestFindsRealListeners(t *testing.T) {
	pid, helper := startHelper(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name     string
		port     uint16
		protocol ports.Protocol
		address  string
	}{
		{"tcp4", helper.TCP4, ports.TCP, "127.0.0.1"},
		{"tcp6", helper.TCP6, ports.TCP, "::1"},
		{"udp4", helper.UDP4, ports.UDP, "127.0.0.1"},
		{"udp6", helper.UDP6, ports.UDP, "::1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.port == 0 {
				if tt.address == "::1" {
					t.Skip("IPv6 is not available here")
				}
				t.Fatal("helper could not listen")
			}
			got := scanPort(t, tt.port)
			if got.Protocol != tt.protocol || got.Address.String() != tt.address || int(got.UID) != os.Getuid() {
				t.Errorf("got %+v", got)
			}
			if len(got.Processes) != 1 {
				t.Fatalf("got %d processes", len(got.Processes))
			}
			p := got.Processes[0]
			if p.PID != pid || p.ParentPID != os.Getpid() || p.Executable != self || int(p.UID) != os.Getuid() || len(p.Args) != 1 {
				t.Errorf("got process %+v", p)
			}
			if age := time.Since(p.StartedAt); age < -5*time.Second || age > time.Minute {
				t.Errorf("start time is %v ago", age)
			}
		})
	}
}

func TestListsEveryHolderOfASharedSocket(t *testing.T) {
	pid, helper := startHelper(t)
	got := scanPort(t, helper.Shared).Processes
	if len(got) != 2 {
		t.Fatalf("got %d holders: %+v", len(got), got)
	}
	if got[0].PID != pid || got[1].ParentPID != pid {
		t.Errorf("want the parent first, got %+v", got)
	}
}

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

func BenchmarkScanAll(b *testing.B) {
	for b.Loop() {
		if _, err := (ports.Service{System: New()}).Scan(b.Context(), ports.Filter{}); err != nil {
			b.Fatal(err)
		}
	}
}
