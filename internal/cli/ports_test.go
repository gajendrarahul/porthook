package cli

import (
	"context"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/ports"
)

var update = flag.Bool("update", false, "rewrite golden files")

// fakePorts applies the filter, as a real inspector does.
type fakePorts []ports.Listener

func (f fakePorts) Listeners(_ context.Context, filter ports.Filter) ([]ports.Listener, error) {
	var out []ports.Listener
	for _, l := range f {
		if filter.Match(l.Protocol, l.Port) {
			out = append(out, l)
		}
	}
	return out, nil
}

var sample = fakePorts{
	{
		Protocol: ports.TCP, Address: netip.MustParseAddr("127.0.0.1"), Port: 3306,
		UID: 102, User: "mysql", Reason: ports.ReasonPermission,
	},
	{
		Protocol: ports.TCP, Address: netip.MustParseAddr("::"), Port: 8000, UID: 1000, User: "me",
		Processes: []ports.Process{
			{
				PID: 50, ParentPID: 1, Name: "node", Executable: "/usr/bin/node",
				Args: []string{"node", "app.js", "--api-key=hunter2"}, UID: 1000, User: "me",
				StartedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			},
			{PID: 51, ParentPID: 50, Name: "node", UID: 1000, User: "me"},
		},
	},
	{
		Protocol: ports.UDP, Address: netip.MustParseAddr("0.0.0.0"), Port: 7000, UID: 4242,
		Processes: []ports.Process{{PID: 60, Name: "evil\x1b[2J\u202e", Args: []string{"\x1b]0;x\x07"}, UID: 4242}},
	},
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s: got:\n%s\nwant:\n%s", name, got, want)
	}
}

func TestPortsJSONMatchesGoldenFiles(t *testing.T) {
	scan := runWith(t, sample, t.TempDir(), nil, "ports", "scan", "--json")
	inspect := runWith(t, sample, t.TempDir(), nil, "ports", "inspect", "8000", "--json")
	if scan.code != exitOK || inspect.code != exitOK || scan.stderr+inspect.stderr != "" {
		t.Fatalf("got %+v, %+v", scan, inspect)
	}
	golden(t, "ports_scan.json", scan.stdout)
	golden(t, "ports_inspect.json", inspect.stdout)

	if bare := runWith(t, sample, t.TempDir(), nil, "ports", "--json"); bare != scan {
		t.Errorf("\"ports\" differs from \"ports scan\": %+v", bare)
	}
}

func TestPortsScanText(t *testing.T) {
	got := runWith(t, sample, t.TempDir(), nil, "ports")
	golden(t, "ports_scan.txt", got.stdout)
	if got.code != exitOK || !strings.Contains(got.stderr, "sudo") {
		t.Errorf("got %+v", got)
	}
	if strings.Contains(got.stdout+got.stderr, "hunter2") {
		t.Error("scan must not show command lines")
	}
}

func TestPortSelection(t *testing.T) {
	conf := writeConfig(t, "ports:\n  common: [7000]\n")
	tests := []struct {
		name      string
		dir       string
		args      []string
		want, not string
	}{
		{"configured", conf, nil, "7000 ", "8000"},
		{"flag wins over config", conf, []string{"--port", "8000"}, "8000 ", "7000"},
		{"repeated flag", conf, []string{"-p", "8000", "-p", "1"}, "Nothing listening on: 1\n", "7000"},
		{"all", conf, []string{"--all"}, "3306 ", "Nothing"},
		{"protocol", conf, []string{"--all", "--protocol", "udp"}, "7000 ", "3306"},
		{"nothing found", conf, []string{"--port", "1"}, "Nothing listening on: 1\n", "PORT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runWith(t, sample, tt.dir, nil, append([]string{"ports", "scan"}, tt.args...)...)
			if got.code != exitOK || !strings.Contains(got.stdout, tt.want) || strings.Contains(got.stdout, tt.not) {
				t.Errorf("got %+v", got)
			}
		})
	}
	if got := runWith(t, fakePorts{}, conf, nil, "ports", "--all"); got.stdout != "No listening ports found.\n" {
		t.Errorf("empty system: got %+v", got)
	}
}

func TestInspectText(t *testing.T) {
	got := runWith(t, sample, t.TempDir(), nil, "ports", "inspect", "8000")
	for _, want := range []string{"Port 8000/tcp on ::", "Process 50: node", "Process 51: node", "--api-key=***"} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("missing %q in:\n%s", want, got.stdout)
		}
	}
	if strings.Contains(got.stdout, "hunter2") {
		t.Error("secret shown")
	}
	got = runWith(t, sample, t.TempDir(), nil, "ports", "inspect", "3306")
	if !strings.Contains(got.stdout, "Owner unknown") || !strings.Contains(got.stdout, "mysql") {
		t.Errorf("got %+v", got)
	}
}

func TestPortsNeutraliseTerminalEscapes(t *testing.T) {
	for _, args := range [][]string{
		{"ports", "--all"}, {"ports", "--all", "--json"},
		{"ports", "inspect", "7000"}, {"ports", "inspect", "7000", "--json"},
		{"\x1b[2J"}, {"ports", "inspect", "81"}, {"ports", "stop", "7000"}, {"ports", "stop", "81", "--container", "\x1b"},
	} {
		got := runEnv(t, Env{System: sample, Containers: evilDocker}, t.TempDir(), nil, args...)
		if strings.ContainsAny(got.stdout+got.stderr, "\x1b\x07\u202e") {
			t.Errorf("%q: unsafe output %+v", args, got)
		}
	}
}

func TestInspectNothingListening(t *testing.T) {
	got := runWith(t, sample, t.TempDir(), nil, "ports", "inspect", "9", "--json")
	if got.code != exitMissing || got.stdout != "" || !strings.Contains(got.stderr, `"not_found"`) {
		t.Errorf("got %+v", got)
	}
}

func TestPortsInvalidUsage(t *testing.T) {
	for _, args := range [][]string{
		{"ports", "scan", "--port", "0"}, {"ports", "scan", "--port", "70000"}, {"ports", "scan", "--port", "x"},
		{"ports", "scan", "--port", "80", "--all"}, {"ports", "scan", "--protocol", "sctp"},
		{"ports", "scan", "80"}, {"ports", "inspect"}, {"ports", "inspect", "http"},
		{"ports", "inspect", "0"}, {"ports", "inspect", "65536"}, {"ports", "inspect", "80", "81"},
	} {
		if got := runWith(t, sample, t.TempDir(), nil, args...); got.code != exitUsage || got.stdout != "" {
			t.Errorf("%q: got %+v", args, got)
		}
	}
}

func (fakePorts) Ancestors() ([]int, error)                      { return nil, nil }
func (fakePorts) Signal(ports.Identity, ports.StopMode) error    { return nil }
func (fakePorts) WaitExit(context.Context, ports.Identity) error { return nil }

type unsupportedPorts struct{ fakePorts }

func (unsupportedPorts) Listeners(context.Context, ports.Filter) ([]ports.Listener, error) {
	return nil, ports.ErrUnsupported
}

func TestUnsupportedPlatform(t *testing.T) {
	got := runWith(t, unsupportedPorts{}, t.TempDir(), nil, "ports", "--json")
	if got.code != exitFailure || !strings.Contains(got.stderr, `"unsupported_platform"`) {
		t.Errorf("got %+v", got)
	}
}
