package cli

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/docker"
	"github.com/gajendrarahul/porthook/internal/ports"
)

type fakeDocker struct {
	ports []ports.PublishedPort
	err   error
	stops []string
}

func (f *fakeDocker) Published(context.Context) ([]ports.PublishedPort, error) {
	return slices.Clone(f.ports), f.err
}

func (f *fakeDocker) Stop(_ context.Context, id string, timeout time.Duration) error {
	f.stops = append(f.stops, id+" "+timeout.String())
	f.ports = nil
	return nil
}

var evilDocker = &fakeDocker{ports: []ports.PublishedPort{{
	Container: ports.Container{ID: "1", Name: "\x1b[2J", Image: "\x07", Project: "\u202e"},
	Protocol:  ports.TCP, Address: netip.IPv4Unspecified(), Port: 81,
}}}

// liveSystem lets its processes be stopped.
type liveSystem struct {
	fakePorts
	signals  []ports.StopMode
	stubborn bool
	respawn  bool
	denied   bool
	parent   int
}

func (s *liveSystem) Ancestors() ([]int, error) { return []int{s.parent}, nil }

func (s *liveSystem) Signal(id ports.Identity, mode ports.StopMode) error {
	if s.denied {
		return ports.ErrPermission
	}
	s.signals = append(s.signals, mode)
	if !s.stubborn && !s.respawn {
		s.fakePorts = slices.DeleteFunc(slices.Clone(s.fakePorts), func(l ports.Listener) bool {
			return slices.ContainsFunc(l.Processes, func(p ports.Process) bool { return p.PID == id.PID })
		})
	}
	return nil
}

func (s *liveSystem) WaitExit(ctx context.Context, _ ports.Identity) error {
	if s.stubborn {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func database() *fakeDocker {
	return &fakeDocker{ports: []ports.PublishedPort{{
		Container: ports.Container{ID: "0123456789abcdef", Name: "app-db", Image: "mysql:8", Project: "app"},
		Protocol:  ports.TCP, Address: netip.IPv4Unspecified(), Port: 3306, ContainerPort: 3306,
	}}}
}

// forwarded is Docker's hidden socket for database.
var forwarded = ports.Listener{
	Protocol: ports.TCP, Address: netip.IPv6Unspecified(), Port: 3306, User: "root", Reason: ports.ReasonPermission,
}

func TestStopAsksFirst(t *testing.T) {
	for _, tt := range []struct {
		answer  string
		code    int
		signals int
	}{{"y\n", exitOK, 1}, {"YES\n", exitOK, 1}, {"\n", exitRefused, 0}, {"n\n", exitRefused, 0}, {"", exitRefused, 0}, {"yeah\n", exitRefused, 0}} {
		sys := &liveSystem{fakePorts: sample}
		got := runEnv(t, Env{System: sys, Interactive: true, Stdin: strings.NewReader(tt.answer)}, t.TempDir(), nil, "ports", "stop", "8000")
		if got.code != tt.code || len(sys.signals) != tt.signals {
			t.Errorf("answer %q: got %+v, signals %v", tt.answer, got, sys.signals)
		}
		for _, want := range []string{"Process 50: node", "--api-key=***", "8000/tcp", "[y/N]"} {
			if !strings.Contains(got.stderr, want) {
				t.Errorf("prompt does not contain %q: %s", want, got.stderr)
			}
		}
		if strings.Contains(got.stderr, "hunter2") {
			t.Error("prompt shows a secret")
		}
	}
}

func TestStopSuccess(t *testing.T) {
	t.Parallel()
	sys := &liveSystem{fakePorts: sample}
	got := runEnv(t, Env{System: sys}, t.TempDir(), nil, "ports", "stop", "8000", "--yes")
	if got.code != exitOK || got.stdout != "Stopped process 50 (node). Port 8000 is free.\n" || !slices.Equal(sys.signals, []ports.StopMode{ports.Graceful}) {
		t.Errorf("got %+v, signals %v", got, sys.signals)
	}
	sys = &liveSystem{fakePorts: sample}
	got = runEnv(t, Env{System: sys}, t.TempDir(), nil, "ports", "stop", "8000", "--yes", "--force", "--json")
	golden(t, "ports_stop.json", got.stdout)
	if got.code != exitOK || !slices.Equal(sys.signals, []ports.StopMode{ports.Force}) {
		t.Errorf("got %+v, signals %v", got, sys.signals)
	}
}

func TestStopRefusals(t *testing.T) {
	ambiguous := append(slices.Clone(sample), ports.Listener{
		Protocol: ports.UDP, Address: netip.IPv6Unspecified(), Port: 8000, Processes: []ports.Process{{PID: 90, Name: "other"}},
	})
	tests := []struct {
		name string
		sys  *liveSystem
		args []string
		exit int
		code string
	}{
		{"no confirmation", &liveSystem{fakePorts: sample}, []string{"8000"}, exitRefused, "confirmation_required"},
		{"hidden owner", &liveSystem{fakePorts: sample}, []string{"3306", "--yes"}, exitPermission, "owner_unknown"},
		{"two owners", &liveSystem{fakePorts: ambiguous}, []string{"8000", "--yes"}, exitRefused, "ambiguous_target"},
		{"own parent", &liveSystem{fakePorts: sample, parent: 50}, []string{"8000", "--yes"}, exitRefused, "protected"},
		{"not permitted", &liveSystem{fakePorts: sample, denied: true}, []string{"8000", "--yes"}, exitPermission, "permission_denied"},
		{"free port", &liveSystem{fakePorts: sample}, []string{"9", "--yes"}, exitMissing, "not_found"},
		{"wrong PID", &liveSystem{fakePorts: sample}, []string{"8000", "--pid", "7", "--yes"}, exitMissing, "not_found"},
		{"both selectors", &liveSystem{fakePorts: sample}, []string{"8000", "--pid", "7", "--container", "x"}, exitUsage, "invalid_usage"},
		{"bad PID", &liveSystem{fakePorts: sample}, []string{"8000", "--pid", "0"}, exitUsage, "invalid_usage"},
		{"empty container", &liveSystem{fakePorts: sample}, []string{"8000", "--container="}, exitUsage, "invalid_usage"},
		{"bad timeout", &liveSystem{fakePorts: sample}, []string{"8000", "--timeout", "0s"}, exitUsage, "invalid_usage"},
		{"bad port", &liveSystem{fakePorts: sample}, []string{"x"}, exitUsage, "invalid_usage"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"ports", "stop", "--json"}, tt.args...)
			got := runEnv(t, Env{System: tt.sys, Interactive: true, Stdin: strings.NewReader("y\n")}, t.TempDir(), nil, args...)
			if got.code != tt.exit || !strings.Contains(got.stderr, `"`+tt.code+`"`) || got.stdout != "" {
				t.Errorf("got %+v", got)
			}
			if len(tt.sys.signals) != 0 {
				t.Errorf("signalled %v", tt.sys.signals)
			}
		})
	}
}

func TestStopAmbiguityResolvedByPID(t *testing.T) {
	sys := &liveSystem{fakePorts: append(slices.Clone(sample), ports.Listener{
		Protocol: ports.UDP, Address: netip.IPv6Unspecified(), Port: 8000, Processes: []ports.Process{{PID: 90, Name: "other"}},
	})}
	got := runEnv(t, Env{System: sys}, t.TempDir(), nil, "ports", "stop", "8000", "--protocol", "udp", "--yes")
	if got.code != exitOK || !strings.HasPrefix(got.stdout, "Stopped process 90 (other).") {
		t.Errorf("got %+v", got)
	}
}

func TestStopTimeoutDoesNotKill(t *testing.T) {
	sys := &liveSystem{fakePorts: sample, stubborn: true}
	got := runEnv(t, Env{System: sys}, writeConfig(t, "ports:\n  stop_timeout: 10ms\n"), nil, "ports", "stop", "8000", "--yes")
	if got.code != exitStillRunning || !strings.Contains(got.stderr, "--force") || !slices.Equal(sys.signals, []ports.StopMode{ports.Graceful}) {
		t.Errorf("got %+v, signals %v", got, sys.signals)
	}
}

func TestStopReportsPortTakenAgain(t *testing.T) {
	t.Parallel()
	sys := &liveSystem{fakePorts: sample, respawn: true}
	got := runEnv(t, Env{System: sys}, t.TempDir(), nil, "ports", "stop", "8000", "--yes")
	if got.code != exitOK || strings.Contains(got.stdout, "free") || !strings.Contains(got.stderr, "still in use") {
		t.Errorf("got %+v", got)
	}
}

func TestStopContainer(t *testing.T) {
	t.Parallel()
	d := database()
	sys := &liveSystem{fakePorts: fakePorts{forwarded}}
	got := runEnv(t, Env{System: sys, Containers: d, Interactive: true, Stdin: strings.NewReader("y\n")}, t.TempDir(), nil,
		"ports", "stop", "3306", "--timeout", "3s")
	if got.code != exitOK || !slices.Equal(d.stops, []string{"0123456789abcdef 3s"}) || len(sys.signals) != 0 {
		t.Errorf("got %+v, stops %v", got, d.stops)
	}
	if !strings.Contains(got.stderr, "Docker will kill it if it has not exited after 3s") {
		t.Errorf("prompt does not explain what Docker does: %s", got.stderr)
	}
}

// A host database on loopback and a container publishing the same port must
// not be confused.
func TestHostAndContainerClaimSamePort(t *testing.T) {
	t.Parallel()
	d := database()
	env := Env{System: &liveSystem{fakePorts: sample}, Containers: d}
	scan := runEnv(t, env, t.TempDir(), nil, "ports", "--port", "3306")
	if !strings.Contains(scan.stdout, "(unknown)") || !strings.Contains(scan.stdout, "3306/tcp  container app-db") {
		t.Errorf("got %+v", scan)
	}
	got := runEnv(t, env, t.TempDir(), nil, "ports", "stop", "3306", "--yes")
	if got.code != exitRefused || !strings.Contains(got.stderr, "app-db") || !strings.Contains(got.stderr, "mysql") || len(d.stops) != 0 {
		t.Errorf("got %+v, stops %v", got, d.stops)
	}
	got = runEnv(t, env, t.TempDir(), nil, "ports", "stop", "3306", "--container", "app-db", "--yes")
	if got.code != exitOK || len(d.stops) != 1 || !strings.Contains(got.stderr, "still in use") {
		t.Errorf("got %+v, stops %v", got, d.stops)
	}
}

func TestContainerInScan(t *testing.T) {
	env := Env{System: fakePorts{forwarded}, Containers: database()}
	golden(t, "ports_scan_container.json", runEnv(t, env, t.TempDir(), nil, "ports", "--port", "3306", "--json").stdout)
	if got := runEnv(t, env, t.TempDir(), nil, "ports", "inspect", "3306"); !strings.Contains(got.stdout, "Container app-db") || !strings.Contains(got.stdout, "mysql:8") {
		t.Errorf("got %+v", got)
	}
	for name, got := range map[string]result{
		"flag":    runEnv(t, env, t.TempDir(), nil, "ports", "--no-docker"),
		"setting": runEnv(t, env, writeConfig(t, "ports:\n  docker: false\n"), nil, "ports"),
	} {
		if strings.Contains(got.stdout, "app-db") {
			t.Errorf("%s did not disable Docker: %+v", name, got)
		}
	}
}

func TestDockerProblemsAreWarnings(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want bool
	}{{errors.New("daemon is on fire"), true}, {ports.ErrNoDocker, false}} {
		got := runEnv(t, Env{System: sample, Containers: &fakeDocker{err: tt.err}}, t.TempDir(), nil, "ports")
		if got.code != exitOK || !strings.Contains(got.stdout, "8000") || strings.Contains(got.stderr, "Containers could not be checked") != tt.want {
			t.Errorf("%v: got %+v", tt.err, got)
		}
	}
}

func TestPublishedPorts(t *testing.T) {
	got := publishedPorts([]docker.Container{{
		ID: "0123456789abcdef", Labels: map[string]string{composeProjectLabel: "app"},
		Ports: []docker.Port{
			{IP: "::", PrivatePort: 80, PublicPort: 8080, Type: "tcp"},
			{IP: "", PrivatePort: 53, PublicPort: 53, Type: "udp"},
			{PrivatePort: 90, Type: "tcp"}, // not published
			{IP: "::", PrivatePort: 1, PublicPort: 1, Type: "sctp"},
		},
	}})
	if len(got) != 2 || got[0].Container.Name != "0123456789ab" || got[0].Container.Project != "app" ||
		got[0].Port != 8080 || got[0].ContainerPort != 80 || !got[1].Address.IsUnspecified() {
		t.Errorf("got %+v", got)
	}
}

func TestTUINeedsTerminal(t *testing.T) {
	if got := runEnv(t, Env{System: sample}, t.TempDir(), nil, "tui"); got.code != exitUsage {
		t.Errorf("got %+v", got)
	}
}
