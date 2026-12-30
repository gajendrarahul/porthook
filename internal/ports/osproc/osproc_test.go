package osproc

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"runtime"
	"slices"
	"strings"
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

	stdin, child := io.Closer(os.Stdin), (*exec.Cmd)(nil)
	if runtime.GOOS != "windows" { // which cannot pass sockets this way
		stdin, child = shareSocket(&out, tcp)
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		panic(err)
	}
	waitForParent()
	_ = stdin.Close()
	if child != nil {
		_ = child.Wait()
	}
}

func shareSocket(out *helperPorts, tcp func(network, addr string) (net.Listener, uint16)) (io.Closer, *exec.Cmd) {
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
	return stdin, child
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
	self, err := os.Stat(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	uid := uint32(ports.NoUID)
	if runtime.GOOS != "windows" {
		uid = uint32(os.Getuid())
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
			if got.Protocol != tt.protocol || got.Address.String() != tt.address || got.UID != uid || !strings.EqualFold(got.User, me.Username) {
				t.Errorf("got %+v", got)
			}
			if len(got.Processes) != 1 {
				t.Fatalf("got %d processes", len(got.Processes))
			}
			p := got.Processes[0]
			if p.PID != pid || p.ParentPID != os.Getpid() || p.UID != uid || len(p.Args) != 1 {
				t.Errorf("got process %+v", p)
			}
			if exe, err := os.Stat(p.Executable); err != nil || !os.SameFile(exe, self) {
				t.Errorf("executable %q: %v", p.Executable, err)
			}
			if age := time.Since(p.StartedAt); age < -5*time.Second || age > time.Minute {
				t.Errorf("start time is %v ago", age)
			}
		})
	}
}

func TestListsEveryHolderOfASharedSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows names one owner for each socket")
	}
	pid, helper := startHelper(t)
	got := scanPort(t, helper.Shared).Processes
	if len(got) != 2 {
		t.Fatalf("got %d holders: %+v", len(got), got)
	}
	if got[0].PID != pid || got[1].ParentPID != pid {
		t.Errorf("want the parent first, got %+v", got)
	}
}

func BenchmarkScanAll(b *testing.B) {
	for b.Loop() {
		if _, err := (ports.Service{System: New()}).Scan(b.Context(), ports.Filter{}); err != nil {
			b.Fatal(err)
		}
	}
}

// chooseHelper selects a helper process that this test started.
func chooseHelper(t *testing.T, s ports.Service, pid int, port uint16) ports.Target {
	t.Helper()
	r, err := s.Scan(t.Context(), ports.Filter{Ports: []uint16{port}})
	if err != nil {
		t.Fatal(err)
	}
	target, err := ports.Choose(r, port, ports.Selector{PID: pid})
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func TestStopRealProcess(t *testing.T) {
	pid, helper := startHelper(t)
	s := ports.Service{System: New()}
	after, err := s.Stop(t.Context(), chooseHelper(t, s, pid, helper.TCP4), gentlest(), 5*time.Second)
	if err != nil || len(after.Listeners) != 0 {
		t.Errorf("got %+v, %v", after, err)
	}
}

// gentlest is how a process can be stopped on this system.
func gentlest() ports.StopMode {
	if runtime.GOOS == "windows" {
		return ports.Force
	}
	return ports.Graceful
}

func TestWindowsNeedsForce(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only for Windows")
	}
	pid, helper := startHelper(t)
	s := ports.Service{System: New()}
	target := chooseHelper(t, s, pid, helper.TCP4)
	if _, err := s.Stop(t.Context(), target, ports.Graceful, time.Second); !errors.Is(err, ports.ErrForceOnly) {
		t.Errorf("got %v", err)
	}
	chooseHelper(t, s, pid, helper.TCP4) // still there
}

func TestStubbornProcessNeedsForce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows always uses force")
	}
	pid, helper := startHelperMode(t, "stubborn")
	s := ports.Service{System: New()}
	target := chooseHelper(t, s, pid, helper.TCP4)
	if _, err := s.Stop(t.Context(), target, ports.Graceful, 200*time.Millisecond); !errors.Is(err, ports.ErrStillRunning) {
		t.Fatalf("got %v", err)
	}
	chooseHelper(t, s, pid, helper.TCP4) // still there
	if _, err := s.Stop(t.Context(), target, ports.Force, 5*time.Second); err != nil {
		t.Error(err)
	}
}

func TestChangedIdentityIsNotSignalled(t *testing.T) {
	pid, helper := startHelper(t)
	sys := New()
	s := ports.Service{System: sys}
	id := chooseHelper(t, s, pid, helper.TCP4).Process.Identity()
	id.StartToken++ // as if the PID had been reused
	if err := sys.Signal(id, ports.Force); !errors.Is(err, ports.ErrTargetChanged) {
		t.Errorf("got %v", err)
	}
	chooseHelper(t, s, pid, helper.TCP4) // still there
}

func TestExitedProcess(t *testing.T) {
	const beyondMaxPID = 1 << 22
	id := ports.Identity{PID: beyondMaxPID + 1}
	if err := New().Signal(id, ports.Force); !errors.Is(err, ports.ErrTargetChanged) {
		t.Errorf("Signal: %v", err)
	}
	if err := New().WaitExit(t.Context(), id); err != nil {
		t.Errorf("WaitExit: %v", err)
	}
}

func TestAncestorsIncludeParent(t *testing.T) {
	got, err := New().Ancestors()
	if err != nil || !slices.Contains(got, os.Getppid()) || slices.Contains(got, os.Getpid()) {
		t.Errorf("got %v, %v", got, err)
	}
}
