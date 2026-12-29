package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gajendrarahul/porthook/internal/buildinfo"
	"github.com/gajendrarahul/porthook/internal/ports"
)

type result struct {
	code           int
	stdout, stderr string
}

// run is runWith without a port inspector.
func run(t *testing.T, configDir string, env map[string]string, args ...string) result {
	t.Helper()
	return runWith(t, nil, configDir, env, args...)
}

// runWith executes a command isolated from the real environment. configDir may be
// empty when the command should not need one.
func runWith(t *testing.T, sys ports.System, configDir string, env map[string]string, args ...string) result {
	t.Helper()
	return runEnv(t, Env{System: sys}, configDir, env, args...)
}

// runEnv is the general form. It fills in the parts of e that tests share.
func runEnv(t *testing.T, e Env, configDir string, env map[string]string, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	e.Stdout, e.Stderr = &stdout, &stderr
	e.LookupEnv = func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	e.UserConfigDir = func() (string, error) {
		if configDir == "" {
			return "", errors.New("no config directory")
		}
		return configDir, nil
	}
	e.Build = buildinfo.Info{
		Version: "v0.1.0", Commit: "abc123", Date: "2026-01-02T03:04:05Z",
		Go: "go1.27.0", Platform: "linux/amd64",
	}
	code := Run(t.Context(), args, e)
	return result{code, stdout.String(), stderr.String()}
}

func writeConfig(t *testing.T, contents string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, buildinfo.Name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, buildinfo.Name, "config.yaml"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestVersionJSONMatchesGoldenFile(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("testdata", "version.json"))
	if err != nil {
		t.Fatal(err)
	}
	got := run(t, "", nil, "version", "--json")
	if got.code != exitOK || got.stderr != "" {
		t.Fatalf("code %d, stderr %q", got.code, got.stderr)
	}
	if got.stdout != string(want) {
		t.Errorf("got:\n%s\nwant:\n%s", got.stdout, want)
	}
}

func TestVersionText(t *testing.T) {
	got := run(t, "", nil, "version")
	if got.code != exitOK || !strings.HasPrefix(got.stdout, "porthook v0.1.0\n") {
		t.Errorf("got %+v", got)
	}
}

func TestVersionWorksWithBrokenConfig(t *testing.T) {
	if got := run(t, writeConfig(t, "nope: ["), nil, "version"); got.code != exitOK {
		t.Errorf("got %+v", got)
	}
}

func TestHelpGoesToStdout(t *testing.T) {
	for _, args := range [][]string{{}, {"--help"}, {"config"}} {
		got := run(t, "", nil, args...)
		if got.code != exitOK || !strings.Contains(got.stdout, "Usage:") || got.stderr != "" {
			t.Errorf("%q: got %+v", args, got)
		}
	}
}

func TestInvalidUsageExitsWithTwo(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown command", []string{"prots"}, "prots"},
		{"unknown subcommand", []string{"config", "nope"}, "nope"},
		{"unknown flag", []string{"--nope"}, "--nope"},
		{"extra argument", []string{"version", "extra"}, "extra"},
		{"unknown completion shell", []string{"completion", "nope"}, "nope"},
		{"extra completion argument", []string{"completion", "bash", "extra"}, "extra"},
		{"bad level", []string{"config", "show", "--log-level", "loud"}, "--log-level"},
		{"missing config file", []string{"config", "show", "--config", missing}, missing},
		{"empty config flag", []string{"config", "path", "--config="}, "--config"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := run(t, t.TempDir(), nil, tt.args...)
			if got.code != exitUsage || got.stdout != "" {
				t.Fatalf("got %+v", got)
			}
			if !strings.HasPrefix(got.stderr, "Error: ") || !strings.Contains(got.stderr, tt.want) {
				t.Errorf("stderr = %q, want it to mention %q", got.stderr, tt.want)
			}
		})
	}
}

func TestInvalidConfigFileExitsWithTwo(t *testing.T) {
	got := run(t, writeConfig(t, "log:\n  levle: info\n"), nil, "config", "show")
	if got.code != exitUsage || !strings.Contains(got.stderr, `line 2: unknown key "levle"`) {
		t.Errorf("got %+v", got)
	}
}

func TestErrorsAsJSON(t *testing.T) {
	// --json comes after the bad flag, so parsing never reaches it.
	for _, args := range [][]string{{"--json", "prots"}, {"--nope", "--json"}} {
		got := run(t, "", nil, args...)
		var body struct {
			SchemaVersion int `json:"schema_version"`
			Error         struct{ Code, Message string }
		}
		if err := json.Unmarshal([]byte(got.stderr), &body); err != nil {
			t.Fatalf("%q: %v in %q", args, err, got.stderr)
		}
		if got.code != exitUsage || body.SchemaVersion != 1 || body.Error.Code != "invalid_usage" || body.Error.Message == "" {
			t.Errorf("%q: got %+v", args, got)
		}
	}
}

func TestConfigShow(t *testing.T) {
	dir := writeConfig(t, "log:\n  level: info\n")
	got := run(t, dir, nil, "config", "show")
	if got.code != exitOK || !strings.Contains(got.stdout, "log.level = info (file)") {
		t.Errorf("got %+v", got)
	}
	got = run(t, dir, map[string]string{"PORTHOOK_LOG_LEVEL": "error"}, "config", "show", "--json")
	if got.code != exitOK || !strings.Contains(got.stdout, `"source": "environment"`) {
		t.Errorf("got %+v", got)
	}
}

func TestLogsGoToStderr(t *testing.T) {
	got := run(t, t.TempDir(), nil, "config", "show", "--json", "--log-level", "debug")
	if !strings.Contains(got.stderr, "configuration loaded") {
		t.Errorf("stderr = %q", got.stderr)
	}
	if !json.Valid([]byte(got.stdout)) {
		t.Errorf("logging corrupted stdout: %q", got.stdout)
	}
	if got := run(t, t.TempDir(), nil, "config", "show"); got.stderr != "" {
		t.Errorf("default level should be quiet, got %q", got.stderr)
	}
}

func TestCompletion(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		got := run(t, "", nil, "completion", shell)
		if got.code != exitOK || !strings.Contains(got.stdout, "porthook") || got.stderr != "" {
			t.Errorf("%s: code %d, stderr %q", shell, got.code, got.stderr)
		}
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestOutputFailureExitsWithOne(t *testing.T) {
	var stderr bytes.Buffer
	code := Run(t.Context(), []string{"version"}, Env{Stdout: brokenWriter{}, Stderr: &stderr})
	if code != exitFailure || !strings.Contains(stderr.String(), "disk full") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
}
