//go:build !linux

package osproc

import (
	"context"

	"github.com/gajendrarahul/porthook/internal/ports"
)

type unsupported struct{}

func newInspector() ports.Inspector { return unsupported{} }

func (unsupported) Listeners(context.Context, ports.Filter) ([]ports.Listener, error) {
	return nil, ports.ErrUnsupported
}
