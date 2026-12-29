package osproc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"time"

	"github.com/gajendrarahul/porthook/internal/ports"
)

const exitPollInterval = 25 * time.Millisecond

// Ancestors returns the processes that led to this one, nearest first.
func (in inspector) Ancestors() ([]int, error) {
	var out []int
	for pid := os.Getppid(); pid > 0; {
		out = append(out, pid)
		st, err := in.stat(pid)
		if err != nil {
			return out, fmt.Errorf("find parent processes: %w", err)
		}
		pid = st.parent
	}
	return out, nil
}

// Signal asks a process to stop, after checking that it is still the same one.
//
// The order matters. os.FindProcess opens a handle (a pidfd) that keeps
// referring to one process even if its PID is reused. Checking the identity
// after that means the signal cannot reach a different process. On kernels
// before 5.4 there is no handle, which leaves a very short race.
func (in inspector) Signal(id ports.Identity, mode ports.StopMode) error {
	p, err := os.FindProcess(id.PID)
	if err != nil {
		return fmt.Errorf("open process %d: %w", id.PID, err)
	}
	defer func() { _ = p.Release() }()

	running, err := in.running(id)
	if err != nil {
		return err
	}
	if !running {
		return ports.ErrTargetChanged
	}
	sig := syscall.SIGTERM
	if mode == ports.Force {
		sig = syscall.SIGKILL
	}
	switch err := p.Signal(sig); {
	case errors.Is(err, os.ErrProcessDone):
		return nil // it exited by itself a moment ago
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("stop process %d: %w", id.PID, ports.ErrPermission)
	case err != nil:
		return fmt.Errorf("stop process %d: %w", id.PID, err)
	}
	return nil
}

// WaitExit returns nil once the process has exited, or the context's error.
func (in inspector) WaitExit(ctx context.Context, id ports.Identity) error {
	tick := time.NewTicker(exitPollInterval)
	defer tick.Stop()
	for {
		running, err := in.running(id)
		if err != nil || !running {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func (in inspector) running(id ports.Identity) (bool, error) {
	st, err := in.stat(id.PID)
	if err != nil {
		if exited(err) {
			return false, nil
		}
		return false, fmt.Errorf("check process %d: %w", id.PID, err)
	}
	return st.startTicks == id.StartToken && st.state != "Z" && st.state != "X", nil
}

func (in inspector) stat(pid int) (stat, error) {
	data, err := os.ReadFile(in.path(pid, "stat"))
	if err != nil {
		return stat{}, err
	}
	return parseStat(string(data))
}
