// Package config resolves Porthook's settings from flags, the environment, a
// YAML file and defaults, in that order of precedence.
package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Environment variables read by this package. An empty value counts as unset.
const (
	EnvConfig   = "PORTHOOK_CONFIG"
	EnvLogLevel = "PORTHOOK_LOG_LEVEL"
)

const (
	defaultLogLevel    = "warn"
	defaultStopTimeout = 10 * time.Second
)

var defaultCommonPorts = []uint16{80, 443, 3306, 5432, 6379, 8000, 8080, 9000}

// Source says where a value came from.
type Source string

// Sources, from highest to lowest precedence.
const (
	SourceFlag    Source = "flag"
	SourceEnv     Source = "environment"
	SourceFile    Source = "file"
	SourceDefault Source = "default"
)

// Inputs holds everything settings can be resolved from. Nil flags were not
// given.
type Inputs struct {
	ConfigFlag    *string
	LogLevelFlag  *string
	LookupEnv     func(string) (string, bool)
	UserConfigDir func() (string, error)
	AppName       string
}

// Location is the configuration file in use. The file may not exist.
type Location struct {
	Path   string
	Source Source
}

// LogLevel is a resolved log level.
type LogLevel struct {
	Level  slog.Level
	Source Source
}

// PortList is a resolved list of ports, sorted and without duplicates.
type PortList struct {
	Ports  []uint16
	Source Source
}

// Duration is a resolved length of time.
type Duration struct {
	Value  time.Duration
	Source Source
}

// Bool is a resolved on/off setting.
type Bool struct {
	Value  bool
	Source Source
}

// Config holds the effective settings.
type Config struct {
	Location    Location
	FileLoaded  bool
	LogLevel    LogLevel
	CommonPorts PortList
	StopTimeout Duration
	Docker      Bool
	Webhook     Webhook
	Replay      Replay
	Signatures  []SignatureProfile // sorted by name
}

// file mirrors the YAML document. Pointers distinguish absent values.
type file struct {
	Log struct {
		Level *string `yaml:"level"`
	} `yaml:"log"`
	Ports struct {
		Common      *[]int  `yaml:"common"`
		StopTimeout *string `yaml:"stop_timeout"`
		Docker      *bool   `yaml:"docker"`
	} `yaml:"ports"`
	Webhook    webhookFile              `yaml:"webhook"`
	Replay     replayFile               `yaml:"replay"`
	Signatures map[string]signatureFile `yaml:"signatures"`
}

// Locate finds the configuration file path without reading the file.
func Locate(in Inputs) (Location, error) {
	if in.ConfigFlag != nil {
		if *in.ConfigFlag == "" {
			return Location{}, errors.New("--config needs a file path")
		}
		return Location{*in.ConfigFlag, SourceFlag}, nil
	}
	if v := in.env(EnvConfig); v != "" {
		return Location{v, SourceEnv}, nil
	}
	dir, err := in.UserConfigDir()
	if err != nil {
		return Location{}, fmt.Errorf("find the user config directory (use --config to name a file): %w", err)
	}
	return Location{filepath.Join(dir, in.AppName, "config.yaml"), SourceDefault}, nil
}

// Load resolves and validates all settings.
func Load(in Inputs) (Config, error) {
	loc, err := Locate(in)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{Location: loc}

	var f file
	data, err := os.ReadFile(loc.Path)
	switch {
	case err == nil:
		if f, err = parse(data); err != nil {
			return Config{}, fmt.Errorf("config file %s: %w", loc.Path, err)
		}
		cfg.FileLoaded = true
	case errors.Is(err, fs.ErrNotExist) && loc.Source == SourceDefault:
		// The default file is optional.
	default:
		return Config{}, fmt.Errorf("read config file: %w", err)
	}

	if cfg.LogLevel, err = in.logLevel(f); err != nil {
		return Config{}, err
	}
	if cfg.CommonPorts, err = commonPorts(f); err != nil {
		return Config{}, fmt.Errorf("ports.common in config file: %w", err)
	}
	cfg.StopTimeout = Duration{defaultStopTimeout, SourceDefault}
	if s := f.Ports.StopTimeout; s != nil {
		d, err := time.ParseDuration(*s)
		if err != nil || d <= 0 {
			return Config{}, fmt.Errorf("ports.stop_timeout in config file: %q is not a positive duration such as 10s", *s)
		}
		cfg.StopTimeout = Duration{d, SourceFile}
	}
	cfg.Docker = Bool{true, SourceDefault}
	if f.Ports.Docker != nil {
		cfg.Docker = Bool{*f.Ports.Docker, SourceFile}
	}
	if cfg.Webhook, err = resolveWebhook(f.Webhook); err != nil {
		return Config{}, err
	}
	if cfg.Replay, err = resolveReplay(f.Replay); err != nil {
		return Config{}, err
	}
	if cfg.Signatures, err = resolveSignatures(f.Signatures); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (in Inputs) env(key string) string {
	v, _ := in.LookupEnv(key)
	return v
}

func (in Inputs) logLevel(f file) (LogLevel, error) {
	// Validate the file even when a flag or variable overrides it, so that a
	// mistake there is not hidden.
	if f.Log.Level != nil {
		if _, err := parseLevel(*f.Log.Level); err != nil {
			return LogLevel{}, fmt.Errorf("log.level in config file: %w", err)
		}
	}
	value, source, name := defaultLogLevel, SourceDefault, "default log level"
	switch env := in.env(EnvLogLevel); {
	case in.LogLevelFlag != nil:
		value, source, name = *in.LogLevelFlag, SourceFlag, "--log-level"
	case env != "":
		value, source, name = env, SourceEnv, EnvLogLevel
	case f.Log.Level != nil:
		value, source, name = *f.Log.Level, SourceFile, "log.level"
	}
	level, err := parseLevel(value)
	if err != nil {
		return LogLevel{}, fmt.Errorf("%s: %w", name, err)
	}
	return LogLevel{level, source}, nil
}

func commonPorts(f file) (PortList, error) {
	if f.Ports.Common == nil {
		return PortList{slices.Clone(defaultCommonPorts), SourceDefault}, nil
	}
	if len(*f.Ports.Common) == 0 {
		return PortList{}, errors.New("list at least one port, or remove the key to use the defaults")
	}
	list, err := ParsePorts(*f.Ports.Common)
	return PortList{list, SourceFile}, err
}

// ParsePorts validates port numbers, sorts them and removes duplicates.
func ParsePorts(numbers []int) ([]uint16, error) {
	out := make([]uint16, 0, len(numbers))
	for _, n := range numbers {
		if n < 1 || n > 65535 {
			return nil, fmt.Errorf("port %d is out of range (1-65535)", n)
		}
		out = append(out, uint16(n))
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("unknown level %q (use debug, info, warn or error)", s)
}

func parse(data []byte) (file, error) {
	var f file
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) { // empty, or comments only
			return file{}, nil
		}
		return file{}, friendly(err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return file{}, errors.New("only one YAML document is allowed")
	} else if !errors.Is(err, io.EOF) {
		return file{}, friendly(err)
	}
	return f, nil
}

var unknownField = regexp.MustCompile(`field (.+) not found in type .+`)

// friendly rewrites YAML errors that would otherwise expose Go type names.
func friendly(err error) error {
	var typeErr *yaml.TypeError
	if !errors.As(err, &typeErr) {
		return err
	}
	msgs := make([]string, len(typeErr.Errors))
	for i, m := range typeErr.Errors {
		msgs[i] = unknownField.ReplaceAllString(m, `unknown key "$1"`)
	}
	return errors.New(strings.Join(msgs, "; "))
}
