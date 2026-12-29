// Package cli defines Porthook's commands and connects them to the packages
// that do the work.
package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"

	"github.com/spf13/cobra"

	"github.com/gajendrarahul/porthook/internal/buildinfo"
	"github.com/gajendrarahul/porthook/internal/config"
	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/ports"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
)

// Env is the process environment, passed in so that tests can replace it.
type Env struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Interactive reports whether a person can answer prompts, and FullScreen
	// whether output also goes to a terminal.
	Interactive, FullScreen bool
	// StdoutTerminal reports whether results are shown on a terminal.
	StdoutTerminal bool
	LookupEnv      func(string) (string, bool)
	UserConfigDir  func() (string, error)
	UserDataDir    func() (string, error)
	Build          buildinfo.Info
	System         ports.System
	Containers     ports.ContainerSource
	// Resolver replaces DNS in tests. Nil means the system resolver.
	Resolver replay.Resolver
}

// app carries state shared by the commands of one invocation.
type app struct {
	env      Env
	json     bool
	config   string
	logLevel string
}

// Run executes one command line and returns the process exit code.
func Run(ctx context.Context, args []string, env Env) int {
	a := &app{env: env}
	root := a.rootCommand()
	root.SetArgs(args)

	err := root.ExecuteContext(ctx)
	if err == nil {
		return exitOK
	}
	exit, code := classify(err)
	// Parsing may have failed before it reached --json, so check the raw
	// arguments too. If stderr is unwritable there is nowhere left to report.
	if a.json || slices.Contains(args, "--json") {
		_ = output.JSONError(env.Stderr, code, err.Error())
	} else {
		_, _ = fmt.Fprintf(env.Stderr, "Error: %s\n", output.Clean(err.Error()))
	}
	return exit
}

func (a *app) rootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           buildinfo.Name,
		Short:         "Your local development command center",
		Long:          "Porthook helps you resolve local port conflicts and work with webhooks.",
		Args:          noArgs,
		RunE:          showHelp,
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	// Set before addCompletion, which captures the output stream.
	root.SetOut(a.env.Stdout)
	root.SetErr(a.env.Stderr)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })

	flags := root.PersistentFlags()
	flags.StringVar(&a.config, "config", "", "read settings from this file")
	flags.BoolVar(&a.json, "json", false, "write results as JSON")
	flags.StringVar(&a.logLevel, "log-level", "", "debug, info, warn or error (default warn)")

	root.AddCommand(a.versionCommand(), a.configCommand(), a.portsCommand(), a.webhookCommand(), a.tuiCommand())
	addCompletion(root)
	return root
}

// addCompletion adds Cobra's completion command now, rather than during
// execution, so that its argument errors follow our exit codes.
func addCompletion(root *cobra.Command) {
	root.InitDefaultCompletionCmd()
	for _, cmd := range root.Commands() {
		if cmd.Name() != "completion" {
			continue
		}
		cmd.Args = noArgs
		cmd.RunE = showHelp
		for _, shell := range cmd.Commands() {
			shell.Args = noArgs
		}
	}
}

func (a *app) configInputs(cmd *cobra.Command) config.Inputs {
	in := config.Inputs{
		LookupEnv:     a.env.LookupEnv,
		UserConfigDir: a.env.UserConfigDir,
		AppName:       buildinfo.Name,
	}
	if cmd.Flags().Changed("config") {
		in.ConfigFlag = &a.config
	}
	if cmd.Flags().Changed("log-level") {
		in.LogLevelFlag = &a.logLevel
	}
	return in
}

// load resolves settings and builds the logger. Commands that need neither do
// not call it, so they keep working when the configuration is broken.
func (a *app) load(cmd *cobra.Command) (config.Config, *slog.Logger, error) {
	cfg, err := config.Load(a.configInputs(cmd))
	if err != nil {
		return config.Config{}, nil, usageError{err}
	}
	log := slog.New(slog.NewTextHandler(a.env.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel.Level}))
	log.Debug("configuration loaded",
		"path", cfg.Location.Path, "file_loaded", cfg.FileLoaded, "log_level_source", cfg.LogLevel.Source)
	return cfg, log, nil
}

func noArgs(cmd *cobra.Command, args []string) error {
	if err := cobra.NoArgs(cmd, args); err != nil {
		return usageError{err}
	}
	return nil
}

func showHelp(cmd *cobra.Command, _ []string) error { return cmd.Help() }
