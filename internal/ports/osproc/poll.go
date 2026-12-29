package osproc

import (
	"context"
	"time"
)

const exitPollInterval = 25 * time.Millisecond

// poll waits until running reports false.
func poll(ctx context.Context, running func() (bool, error)) error {
	tick := time.NewTicker(exitPollInterval)
	defer tick.Stop()
	for {
		ok, err := running()
		if err != nil || !ok {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
