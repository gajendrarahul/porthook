package osproc

import (
	"fmt"
	"os"

	"github.com/gajendrarahul/porthook/internal/ports"
)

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
