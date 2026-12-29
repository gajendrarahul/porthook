package config

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// inputs returns Inputs isolated from the real environment and home directory.
// The default config file is written only if contents is non-nil.
func inputs(t *testing.T, contents *string, env map[string]string) Inputs {
	t.Helper()
	dir := t.TempDir()
	if contents != nil {
		writeFile(t, filepath.Join(dir, "app", "config.yaml"), *contents)
	}
	return Inputs{
		AppName:       "app",
		UserConfigDir: func() (string, error) { return dir, nil },
		LookupEnv:     func(k string) (string, bool) { v, ok := env[k]; return v, ok },
	}
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLogLevelPrecedence(t *testing.T) {
	fileInfo := "log:\n  level: info\n"
	env := map[string]string{EnvLogLevel: "error"}
	tests := []struct {
		name string
		file *string
		env  map[string]string
		flag *string
		want LogLevel
	}{
		{"default", nil, nil, nil, LogLevel{slog.LevelWarn, SourceDefault}},
		{"file over default", &fileInfo, nil, nil, LogLevel{slog.LevelInfo, SourceFile}},
		{"environment over file", &fileInfo, env, nil, LogLevel{slog.LevelError, SourceEnv}},
		{"flag over environment", &fileInfo, env, new("DEBUG"), LogLevel{slog.LevelDebug, SourceFlag}},
		{"empty environment is unset", &fileInfo, map[string]string{EnvLogLevel: ""}, nil, LogLevel{slog.LevelInfo, SourceFile}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := inputs(t, tt.file, tt.env)
			in.LogLevelFlag = tt.flag
			cfg, err := Load(in)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.LogLevel != tt.want {
				t.Errorf("LogLevel = %+v, want %+v", cfg.LogLevel, tt.want)
			}
			if cfg.FileLoaded != (tt.file != nil) {
				t.Errorf("FileLoaded = %v", cfg.FileLoaded)
			}
		})
	}
}

func TestCommonPorts(t *testing.T) {
	cfg, err := Load(inputs(t, nil, nil))
	if err != nil || cfg.CommonPorts.Source != SourceDefault || !slices.Equal(cfg.CommonPorts.Ports, defaultCommonPorts) {
		t.Errorf("default: got %+v, %v", cfg.CommonPorts, err)
	}
	contents := "ports:\n  common: [8080, 3000, 8080]\n"
	cfg, err = Load(inputs(t, &contents, nil))
	if err != nil || cfg.CommonPorts.Source != SourceFile || !slices.Equal(cfg.CommonPorts.Ports, []uint16{3000, 8080}) {
		t.Errorf("file: got %+v, %v", cfg.CommonPorts, err)
	}
}

func TestStopTimeoutAndDocker(t *testing.T) {
	cfg, err := Load(inputs(t, nil, nil))
	if err != nil || cfg.StopTimeout != (Duration{10 * time.Second, SourceDefault}) || cfg.Docker != (Bool{true, SourceDefault}) {
		t.Errorf("default: got %+v, %v", cfg, err)
	}
	contents := "ports:\n  stop_timeout: 1m\n  docker: false\n"
	cfg, err = Load(inputs(t, &contents, nil))
	if err != nil || cfg.StopTimeout != (Duration{time.Minute, SourceFile}) || cfg.Docker != (Bool{false, SourceFile}) {
		t.Errorf("file: got %+v, %v", cfg, err)
	}
}

func TestLocatePrecedence(t *testing.T) {
	env := map[string]string{EnvConfig: "env.yaml"}

	in := inputs(t, nil, env)
	in.ConfigFlag = new("flag.yaml")
	if got, err := Locate(in); err != nil || got != (Location{"flag.yaml", SourceFlag}) {
		t.Errorf("flag: got %+v, %v", got, err)
	}
	in.ConfigFlag = nil
	if got, err := Locate(in); err != nil || got != (Location{"env.yaml", SourceEnv}) {
		t.Errorf("environment: got %+v, %v", got, err)
	}
	in = inputs(t, nil, nil)
	got, err := Locate(in)
	if err != nil || got.Source != SourceDefault || filepath.Base(filepath.Dir(got.Path)) != "app" {
		t.Errorf("default: got %+v, %v", got, err)
	}
}

func TestLocateWithoutHome(t *testing.T) {
	in := inputs(t, nil, nil)
	in.UserConfigDir = func() (string, error) { return "", errors.New("no home") }
	if _, err := Locate(in); err == nil || !strings.Contains(err.Error(), "--config") {
		t.Errorf("error should suggest --config, got %v", err)
	}
	in.ConfigFlag = new("x.yaml")
	if _, err := Locate(in); err != nil {
		t.Errorf("an explicit file must not need a home directory: %v", err)
	}
}

func TestEmptyFilesAreValid(t *testing.T) {
	for _, contents := range []string{"", "# only a comment\n", "log:\n", "---\n"} {
		cfg, err := Load(inputs(t, &contents, nil))
		if err != nil {
			t.Errorf("%q: %v", contents, err)
			continue
		}
		if cfg.LogLevel.Source != SourceDefault {
			t.Errorf("%q: source = %s", contents, cfg.LogLevel.Source)
		}
	}
}

func TestLoadRejects(t *testing.T) {
	tests := []struct {
		name, contents string
		want           []string
	}{
		{"unknown key", "log:\n  levle: info\n", []string{"config.yaml", "line 2", `unknown key "levle"`}},
		{"unknown section", "prots: {}\n", []string{"line 1", `unknown key "prots"`}},
		{"bad level", "log:\n  level: loud\n", []string{"log.level", `"loud"`, "debug, info, warn or error"}},
		{"port out of range", "ports:\n  common: [80, 70000]\n", []string{"ports.common", "70000"}},
		{"bad timeout", "ports:\n  stop_timeout: 10\n", []string{"ports.stop_timeout", `"10"`}},
		{"negative timeout", "ports:\n  stop_timeout: -1s\n", []string{"ports.stop_timeout"}},
		{"docker not a boolean", "ports:\n  docker: maybe\n", []string{"line 2"}},
		{"no ports", "ports:\n  common: []\n", []string{"ports.common"}},
		{"port not a number", "ports:\n  common: [http]\n", []string{"line 2"}},
		{"wrong type", "log: [1]\n", []string{"line 1"}},
		{"duplicate key", "log:\n  level: info\n  level: warn\n", []string{"line 3"}},
		{"bad syntax", "log: [\n", []string{"config.yaml"}},
		{"second document", "log: {}\n---\nlog: {}\n", []string{"one YAML document"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(inputs(t, &tt.contents, nil))
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "config.file") {
				t.Errorf("error exposes a Go type name: %q", err)
			}
		})
	}
}

func TestOverrideDoesNotHideInvalidFile(t *testing.T) {
	contents := "log:\n  level: loud\n"
	in := inputs(t, &contents, nil)
	in.LogLevelFlag = new("info")
	if _, err := Load(in); err == nil {
		t.Error("expected the invalid file value to be reported")
	}
}

func TestExplicitFileMustExist(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yaml")

	in := inputs(t, nil, nil)
	in.ConfigFlag = &missing
	if _, err := Load(in); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("flag: got %v", err)
	}
	if _, err := Load(inputs(t, nil, map[string]string{EnvConfig: missing})); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("environment: got %v", err)
	}
}
