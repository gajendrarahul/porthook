package osproc

import (
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/ports"
)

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
	after, err := s.Stop(t.Context(), chooseHelper(t, s, pid, helper.TCP4), ports.Graceful, 5*time.Second)
	if err != nil || len(after.Listeners) != 0 {
		t.Errorf("got %+v, %v", after, err)
	}
}

func TestStubbornProcessNeedsForce(t *testing.T) {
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
	if err := New().Signal(id, ports.Graceful); !errors.Is(err, ports.ErrTargetChanged) {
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
