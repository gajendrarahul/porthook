// Package osproc reads sockets and processes from the operating system. Each
// platform's implementation is in a file named after it.
package osproc

import "github.com/gajendrarahul/porthook/internal/ports"

// New returns access to this platform. On platforms without an implementation,
// every operation returns ports.ErrUnsupported.
func New() ports.System { return newSystem() }
