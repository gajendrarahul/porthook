//go:build !linux && !darwin && !windows

package osproc

import (
	"context"

	"github.com/gajendrarahul/porthook/internal/ports"
)

type unsupported struct{}

func newSystem() ports.System { return unsupported{} }

func (unsupported) Listeners(context.Context, ports.Filter) ([]ports.Listener, error) {
	return nil, ports.ErrUnsupported
}

func (unsupported) Ancestors() ([]int, error)                      { return nil, ports.ErrUnsupported }
func (unsupported) Signal(ports.Identity, ports.StopMode) error    { return ports.ErrUnsupported }
func (unsupported) WaitExit(context.Context, ports.Identity) error { return ports.ErrUnsupported }
