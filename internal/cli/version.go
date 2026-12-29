package cli

import (
	"cmp"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/gajendrarahul/porthook/internal/buildinfo"
	"github.com/gajendrarahul/porthook/internal/output"
)

func (a *app) versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show version and build details",
		Args:  noArgs,
		RunE: func(*cobra.Command, []string) error {
			b := a.env.Build
			if a.json {
				return output.JSON(a.env.Stdout, "version", b)
			}
			_, err := fmt.Fprintf(a.env.Stdout, "%s %s\ncommit:   %s\nbuilt:    %s\ngo:       %s\nplatform: %s\n",
				buildinfo.Name, b.Version, cmp.Or(b.Commit, "unknown"), cmp.Or(b.Date, "unknown"), b.Go, b.Platform)
			return err
		},
	}
}
