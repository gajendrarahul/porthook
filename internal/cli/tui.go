package cli

import (
	"errors"
	"time"

	"github.com/spf13/cobra"

	"github.com/gajendrarahul/porthook/internal/tui"
)

func (a *app) tuiCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Browse ports and webhooks interactively",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.json || !a.env.FullScreen {
				return usageError{errors.New("tui needs a terminal and cannot be used with --json; use \"ports\" in scripts")}
			}
			cfg, _, err := a.load(cmd)
			if err != nil {
				return err
			}
			return tui.Run(cmd.Context(), a.env.Stdin, a.env.Stdout, tui.Options{
				Service:     a.service(cfg),
				CommonPorts: cfg.CommonPorts.Ports,
				StopTimeout: cfg.StopTimeout.Value,
				Webhooks: tui.Webhooks{
					Requests: tuiRequests{a}, Replay: a.replayService(cfg), Destination: cfg.Replay.DefaultDestination.Value,
					Profiles: a.profiles(cfg), Refresh: 2 * time.Second,
				},
			})
		},
	}
}
