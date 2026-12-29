// Command porthook helps developers resolve local port conflicts and work with
// webhooks.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/charmbracelet/x/term"

	"github.com/gajendrarahul/porthook/internal/buildinfo"
	"github.com/gajendrarahul/porthook/internal/cli"
	"github.com/gajendrarahul/porthook/internal/config"
	"github.com/gajendrarahul/porthook/internal/docker"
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
		Stdin:          os.Stdin,
		Stdout:         os.Stdout,
		Stderr:         os.Stderr,
		LookupEnv:      os.LookupEnv,
		UserConfigDir:  os.UserConfigDir,
		UserDataDir:    func() (string, error) { return config.UserDataDir(os.LookupEnv, os.UserHomeDir) },
		StdoutTerminal: term.IsTerminal(os.Stdout.Fd()),
		Build:          buildinfo.Read(),
		System:         osproc.New(),
		Containers:     cli.NewContainerSource(docker.New(os.LookupEnv, os.UserHomeDir)),
		Interactive:    term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stderr.Fd()),
		FullScreen:     term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()),
	})
}
