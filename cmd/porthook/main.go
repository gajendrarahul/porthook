// Command porthook helps developers resolve local port conflicts and work with
// webhooks.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/gajendrarahul/porthook/internal/buildinfo"
	"github.com/gajendrarahul/porthook/internal/cli"
	"github.com/gajendrarahul/porthook/internal/ports/osproc"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// After the first signal, restore default handling so that a second one
	// exits immediately.
	context.AfterFunc(ctx, stop)

	return cli.Run(ctx, os.Args[1:], cli.Env{
		Stdout:        os.Stdout,
		Stderr:        os.Stderr,
		LookupEnv:     os.LookupEnv,
		UserConfigDir: os.UserConfigDir,
		Build:         buildinfo.Read(),
		Ports:         osproc.New(),
	})
}
