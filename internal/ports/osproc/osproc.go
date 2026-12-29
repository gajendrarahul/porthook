// Package osproc reads sockets and processes from the operating system. Each
// platform's implementation is in a file named after it.
package osproc

import "github.com/gajendrarahul/porthook/internal/ports"

// New returns the inspector for this platform. On platforms without an
// implementation, it returns ports.ErrUnsupported when used.
func New() ports.Inspector { return newInspector() }
