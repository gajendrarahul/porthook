package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gajendrarahul/porthook/internal/config"
	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/webhook"
)

type configPathResult struct {
	Path   string        `json:"path"`
	Source config.Source `json:"source"`
}

type configShowResult struct {
	File     configFile `json:"file"`
	Settings []setting  `json:"settings"`
}

type configFile struct {
	Path   string `json:"path"`
	Loaded bool   `json:"loaded"`
}

type setting struct {
	Key    string        `json:"key"`
	Value  any           `json:"value"`
	Source config.Source `json:"source"`
}

func orUnlimited[T comparable](value T, shown any) any {
	var zero T
	if value == zero {
		return config.Unlimited
	}
	return shown
}

func (a *app) configCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Inspect configuration",
		Args:  noArgs,
		RunE:  showHelp,
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "path",
			Short: "Show which configuration file is used",
			Args:  noArgs,
			RunE:  a.runConfigPath,
		},
		&cobra.Command{
			Use:   "show",
			Short: "Show effective settings and where each came from",
			Args:  noArgs,
			RunE:  a.runConfigShow,
		},
	)
	return cmd
}

func (a *app) runConfigPath(cmd *cobra.Command, _ []string) error {
	loc, err := config.Locate(a.configInputs(cmd))
	if err != nil {
		return usageError{err}
	}
	if a.json {
		return output.JSON(a.env.Stdout, "config.path", configPathResult(loc))
	}
	_, err = fmt.Fprintln(a.env.Stdout, loc.Path)
	return err
}

func (a *app) runConfigShow(cmd *cobra.Command, _ []string) error {
	cfg, _, err := a.load(cmd)
	if err != nil {
		return err
	}
	result := configShowResult{
		File: configFile{cfg.Location.Path, cfg.FileLoaded},
		Settings: []setting{
			{"log.level", strings.ToLower(cfg.LogLevel.Level.String()), cfg.LogLevel.Source},
			{"ports.common", cfg.CommonPorts.Ports, cfg.CommonPorts.Source},
			{"ports.stop_timeout", cfg.StopTimeout.Value.String(), cfg.StopTimeout.Source},
			{"ports.docker", cfg.Docker.Value, cfg.Docker.Source},
		},
	}
	w := cfg.Webhook
	result.Settings = append(result.Settings,
		setting{"webhook.host", w.Host.Value, w.Host.Source},
		setting{"webhook.port", w.Port.Value, w.Port.Source},
		setting{"webhook.response_status", w.ResponseStatus.Value, w.ResponseStatus.Source},
		setting{"webhook.max_body_size", config.FormatSize(w.MaxBodySize.Value), w.MaxBodySize.Source},
		setting{"webhook.max_concurrent", w.MaxConcurrent.Value, w.MaxConcurrent.Source},
		setting{"webhook.drop_headers", w.DropHeaders.Value, w.DropHeaders.Source},
		setting{"webhook.redact_headers", w.RedactHeaders.Value, w.RedactHeaders.Source},
		setting{"webhook.retention.max_age", orUnlimited(w.MaxAge.Value, w.MaxAge.Value.String()), w.MaxAge.Source},
		setting{"webhook.retention.max_requests", orUnlimited(w.MaxRequests.Value, w.MaxRequests.Value), w.MaxRequests.Source},
		setting{"webhook.retention.max_total_size", orUnlimited(w.MaxTotalSize.Value, config.FormatSize(w.MaxTotalSize.Value)), w.MaxTotalSize.Source},
	)
	result.Settings = append(result.Settings,
		setting{"replay.default_destination", webhook.Redactor{}.Target(cfg.Replay.DefaultDestination.Value), cfg.Replay.DefaultDestination.Source},
		setting{"replay.allowed_hosts", cfg.Replay.AllowedHosts.Value, cfg.Replay.AllowedHosts.Source},
		setting{"replay.timeout", cfg.Replay.Timeout.Value.String(), cfg.Replay.Timeout.Source},
	)
	for _, p := range cfg.Signatures {
		result.Settings = append(result.Settings,
			setting{"signatures." + p.Name + ".scheme", p.Scheme, config.SourceFile},
			setting{"signatures." + p.Name + ".secret_env", p.SecretEnv, config.SourceFile})
	}
	if a.json {
		return output.JSON(a.env.Stdout, "config.show", result)
	}

	state := "loaded"
	if !result.File.Loaded {
		state = "not found, using defaults"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "File: %s (%s)\n\n", output.Clean(result.File.Path), state)
	for _, s := range result.Settings {
		fmt.Fprintf(&b, "%s = %s (%s)\n", output.Clean(s.Key), output.Clean(fmt.Sprint(s.Value)), s.Source)
	}
	_, err = fmt.Fprint(a.env.Stdout, b.String())
	return err
}
