//go:build linux || darwin

package osproc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"strconv"
	"syscall"

	"github.com/gajendrarahul/porthook/internal/ports"
)

func lookupUser(uid uint32) string {
	u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return "" // callers still have the numeric ID
	}
	return u.Username
}

// cached remembers the results of a slow lookup.
func cached(lookup func(uint32) string) func(uint32) string {
	known := make(map[uint32]string)
	return func(uid uint32) string {
		name, ok := known[uid]
		if !ok {
			name = lookup(uid)
			known[uid] = name
		}
		return name
	}
}

// Signal asks a process to stop, after checking that it is still the same one.
//
// The order matters. On Linux, os.FindProcess opens a handle (a pidfd) that
// keeps referring to one process even if its PID is reused. Checking the
// identity after that means the signal cannot reach a different process. macOS
// and kernels before 5.4 have no handle, which leaves a very short race.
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
	return poll(ctx, func() (bool, error) { return in.running(id) })
}
