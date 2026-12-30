package osproc

import (
	"path/filepath"
	"strings"
)

// commLimit is the least that any kernel keeps of a process name.
const commLimit = 15

// displayName picks the most recognisable name. The kernel's name is best for
// scripts such as gunicorn, whose executable is just "python3", but some
// runtimes replace it: Node.js reports "MainThread". So the kernel's name is
// used only if the executable or the start of the command line confirms it.
func displayName(comm, executable string, args []string) string {
	if executable == "" {
		return comm
	}
	base := filepath.Base(strings.TrimSuffix(executable, " (deleted)"))
	candidates := []string{base}
	for _, arg := range args[:min(2, len(args))] {
		candidates = append(candidates, filepath.Base(arg))
	}
	for _, c := range candidates {
		if comm == c || len(comm) >= commLimit && strings.HasPrefix(c, comm) {
			return c
		}
	}
	return base
}
