package ports

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	wild4 = netip.MustParseAddr("0.0.0.0")
	wild6 = netip.MustParseAddr("::")
	loop  = netip.MustParseAddr("127.0.0.1")
)

func listener(addr netip.Addr, port uint16, uid uint32, ps ...Process) Listener {
	l := Listener{Protocol: TCP, Address: addr, Port: port, UID: uid, Processes: ps}
	if len(ps) == 0 {
		l.Reason = ReasonPermission
	}
	return l
}

func published(name string, addr netip.Addr, port uint16) PublishedPort {
	return PublishedPort{Container: Container{ID: "id-" + name, Name: name}, Protocol: TCP, Address: addr, Port: port}
}

// fakeSystem removes a process when it is signalled, unless it is stubborn.
type fakeSystem struct {
	listeners []Listener
	ancestors []int
	stubborn  bool
	signalErr error
	respawn   *Listener
	signals   []StopMode
}

func (f *fakeSystem) Listeners(_ context.Context, filter Filter) ([]Listener, error) {
	return slices.DeleteFunc(slices.Clone(f.listeners), func(l Listener) bool { return !filter.Match(l.Protocol, l.Port) }), nil
}
func (f *fakeSystem) Ancestors() ([]int, error) { return f.ancestors, nil }
func (f *fakeSystem) Signal(id Identity, mode StopMode) error {
	if f.signalErr != nil {
		return f.signalErr
	}
	f.signals = append(f.signals, mode)
	if f.stubborn && mode == Graceful {
		return nil
	}
	f.stubborn = false
	f.listeners = slices.DeleteFunc(f.listeners, func(l Listener) bool {
		return slices.ContainsFunc(l.Processes, func(p Process) bool { return p.PID == id.PID })
	})
	if f.respawn != nil {
		f.listeners = append(f.listeners, *f.respawn)
	}
	return nil
}
func (f *fakeSystem) WaitExit(ctx context.Context, _ Identity) error {
	if f.stubborn {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

type fakeContainers struct {
	ports   []PublishedPort
	err     error
	stopped []string
	timeout time.Duration
	sys     *fakeSystem
}

func (f *fakeContainers) Published(context.Context) ([]PublishedPort, error) {
	return slices.Clone(f.ports), f.err
}
func (f *fakeContainers) Stop(_ context.Context, id string, timeout time.Duration) error {
	f.stopped, f.timeout = append(f.stopped, id), timeout
	f.ports = slices.DeleteFunc(f.ports, func(p PublishedPort) bool { return p.Container.ID == id })
	if f.sys != nil {
		f.sys.listeners = nil
	}
	return nil
}

func scan(t *testing.T, s Service) Result {
	t.Helper()
	r, err := s.Scan(t.Context(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAttribution(t *testing.T) {
	proxy := Process{PID: 9, Name: "docker-proxy"}
	node := Process{PID: 8, Name: "node"}
	tests := []struct {
		name     string
		listener Listener
		address  netip.Addr
		want     bool
	}{
		{"hidden root wildcard (Docker Desktop on WSL2)", listener(wild6, 80, 0), wild4, true},
		{"visible forwarder", listener(wild4, 80, 0, proxy), wild4, true},
		{"same specific address", listener(loop, 80, 0), loop, true},
		{"host database on loopback", listener(loop, 80, 102), wild4, false},
		{"root on loopback, published on wildcard", listener(loop, 80, 0), wild4, false},
		{"hidden process of another user", listener(wild4, 80, 102), wild4, false},
		{"visible host process", listener(wild4, 80, 1000, node), wild4, false},
		{"forwarder and host process", listener(wild4, 80, 0, proxy, node), wild4, false},
		{"other port", listener(wild4, 81, 0), wild4, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := scan(t, Service{
				System:     &fakeSystem{listeners: []Listener{tt.listener}},
				Containers: &fakeContainers{ports: []PublishedPort{published("db", tt.address, 80)}},
			})
			if got := r.Listeners[0].Owner() == OwnerContainer; got != tt.want || (len(r.Detached) == 0) != tt.want {
				t.Errorf("attributed = %v, detached = %+v", got, r.Detached)
			}
		})
	}
}

func TestDetachedAddressFamiliesAreCombined(t *testing.T) {
	r := scan(t, Service{System: &fakeSystem{}, Containers: &fakeContainers{ports: []PublishedPort{
		published("db", wild4, 80), published("db", wild6, 80), published("web", loop, 81),
	}}})
	if len(r.Detached) != 2 {
		t.Errorf("got %+v", r.Detached)
	}
}

func TestDockerFailureKeepsListeners(t *testing.T) {
	boom := errors.New("boom")
	r := scan(t, Service{System: &fakeSystem{listeners: []Listener{listener(loop, 80, 0)}}, Containers: &fakeContainers{err: boom}})
	if len(r.Listeners) != 1 || !errors.Is(r.DockerErr, boom) {
		t.Errorf("got %+v", r)
	}
}

func TestChoose(t *testing.T) {
	master, worker := Process{PID: 10, ParentPID: 1, Name: "nginx"}, Process{PID: 11, ParentPID: 10, Name: "nginx"}
	other := Process{PID: 20, ParentPID: 1, Name: "node"}
	web := Container{ID: "abc123", Name: "web"}
	forwarded := listener(wild4, 80, 0, Process{PID: 9, Name: "docker-proxy"})
	forwarded.Container = &web
	hostDB := listener(loop, 80, 102)
	detached := []PublishedPort{published("db", wild4, 80)}

	tests := []struct {
		name string
		r    Result
		sel  Selector
		want string // target, or empty for an error
		err  error
	}{
		{"one process", Result{Listeners: []Listener{listener(loop, 80, 1, other)}}, Selector{}, "process 20 (node)", nil},
		{"both address families", Result{Listeners: []Listener{listener(wild4, 80, 1, other), listener(wild6, 80, 1, other)}}, Selector{}, "process 20 (node)", nil},
		{"master, not worker", Result{Listeners: []Listener{listener(wild4, 80, 1, worker, master)}}, Selector{}, "process 10 (nginx)", nil},
		{"worker by PID", Result{Listeners: []Listener{listener(wild4, 80, 1, worker, master)}}, Selector{PID: 11}, "process 11 (nginx)", nil},
		{"container, not its forwarder", Result{Listeners: []Listener{forwarded}}, Selector{}, "container web", nil},
		{"container by ID", Result{Listeners: []Listener{forwarded}}, Selector{Container: "abc"}, "container web", nil},
		{"forwarder by PID", Result{Listeners: []Listener{forwarded}}, Selector{PID: 9}, "", ErrNotFound},
		{"detached container only", Result{Detached: detached}, Selector{}, "container db", nil},
		{"unrelated processes", Result{Listeners: []Listener{listener(loop, 80, 1, other), listener(wild6, 80, 1, master)}}, Selector{}, "", ErrAmbiguous},
		{"hidden host process and container", Result{Listeners: []Listener{hostDB}, Detached: detached}, Selector{}, "", ErrAmbiguous},
		{"container chosen explicitly", Result{Listeners: []Listener{hostDB}, Detached: detached}, Selector{Container: "db"}, "container db", nil},
		{"hidden owner", Result{Listeners: []Listener{hostDB}}, Selector{}, "", ErrOwnerUnknown},
		{"wrong PID", Result{Listeners: []Listener{listener(loop, 80, 1, other)}}, Selector{PID: 99}, "", ErrNotFound},
		{"other port only", Result{Listeners: []Listener{listener(loop, 81, 1, other)}}, Selector{}, "", ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Choose(tt.r, 80, tt.sel)
			if !errors.Is(err, tt.err) {
				t.Fatalf("got error %v, want %v", err, tt.err)
			}
			if tt.want != "" && got.String() != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCheckProtects(t *testing.T) {
	s := Service{System: &fakeSystem{ancestors: []int{77}}}
	for _, p := range []Process{{PID: 1}, {PID: 77}, {PID: 5, Name: "dockerd"}, {PID: 6, Name: "docker-proxy"}, {PID: 7, Name: "com.docker.backend.exe"}} {
		if err := s.Check(Target{Process: &p}, Force); !errors.Is(err, ErrProtected) {
			t.Errorf("%+v: got %v", p, err)
		}
	}
	if err := s.Check(Target{Process: &Process{PID: 8}}, Graceful); err != nil {
		t.Error(err)
	}
}

type forceOnlySystem struct{ *fakeSystem }

func (forceOnlySystem) ForceOnly() bool { return true }

func TestForceOnlySystem(t *testing.T) {
	sys, s, target := stopNode(t)
	s.System = forceOnlySystem{sys}
	if _, err := s.Stop(t.Context(), target, Graceful, time.Second); !errors.Is(err, ErrForceOnly) || len(sys.signals) != 0 {
		t.Errorf("graceful: %v, signals %v", err, sys.signals)
	}
	if err := s.Check(target, Force); err != nil {
		t.Errorf("force: %v", err)
	}
	if err := s.Check(Target{Container: &Container{}}, Graceful); err != nil {
		t.Errorf("container: %v", err) // Docker does the asking
	}
}

// stopNode sets up a process on port 80 and chooses it.
func stopNode(t *testing.T) (*fakeSystem, Service, Target) {
	t.Helper()
	sys := &fakeSystem{listeners: []Listener{listener(loop, 80, 1, Process{PID: 20, StartToken: 5, Name: "node"})}}
	s := Service{System: sys}
	target, err := Choose(scan(t, s), 80, Selector{})
	if err != nil {
		t.Fatal(err)
	}
	return sys, s, target
}

func TestStopGraceful(t *testing.T) {
	sys, s, target := stopNode(t)
	after, err := s.Stop(t.Context(), target, Graceful, time.Second)
	if err != nil || len(after.Listeners) != 0 || !slices.Equal(sys.signals, []StopMode{Graceful}) {
		t.Errorf("got %+v, %v, signals %v", after, err, sys.signals)
	}
}

func TestStopNeverEscalates(t *testing.T) {
	sys, s, target := stopNode(t)
	sys.stubborn = true
	if _, err := s.Stop(t.Context(), target, Graceful, 10*time.Millisecond); !errors.Is(err, ErrStillRunning) {
		t.Fatalf("got %v", err)
	}
	if !slices.Equal(sys.signals, []StopMode{Graceful}) {
		t.Errorf("signals = %v", sys.signals)
	}
	if _, err := s.Stop(t.Context(), target, Force, time.Second); err != nil || sys.signals[1] != Force {
		t.Errorf("force: %v, signals %v", err, sys.signals)
	}
}

func TestStopRefusesChangedTarget(t *testing.T) {
	for name, change := range map[string]func(*fakeSystem){
		"PID reused":    func(f *fakeSystem) { f.listeners[0].Processes[0].StartToken = 6 },
		"left the port": func(f *fakeSystem) { f.listeners = nil },
	} {
		sys, s, target := stopNode(t)
		sys.listeners[0].Processes = slices.Clone(sys.listeners[0].Processes)
		change(sys)
		if _, err := s.Stop(t.Context(), target, Graceful, time.Second); !errors.Is(err, ErrTargetChanged) || len(sys.signals) != 0 {
			t.Errorf("%s: got %v, signals %v", name, err, sys.signals)
		}
	}
}

func TestStopReportsRestart(t *testing.T) {
	t.Parallel()
	sys, s, target := stopNode(t)
	again := listener(loop, 80, 1, Process{PID: 21, Name: "node"})
	sys.respawn = &again
	after, err := s.Stop(t.Context(), target, Graceful, time.Second)
	if err != nil || len(after.Listeners) != 1 || after.Listeners[0].Processes[0].PID != 21 {
		t.Errorf("got %+v, %v", after, err)
	}
}

func TestStopPermission(t *testing.T) {
	sys, s, target := stopNode(t)
	sys.signalErr = ErrPermission
	if _, err := s.Stop(t.Context(), target, Graceful, time.Second); !errors.Is(err, ErrPermission) {
		t.Errorf("got %v", err)
	}
}

func TestStopContainer(t *testing.T) {
	for _, tt := range []struct {
		mode StopMode
		want time.Duration
	}{{Graceful, 7 * time.Second}, {Force, 0}} {
		sys := &fakeSystem{listeners: []Listener{listener(wild6, 80, 0)}}
		docker := &fakeContainers{ports: []PublishedPort{published("web", wild4, 80)}, sys: sys}
		s := Service{System: sys, Containers: docker}
		target, err := Choose(scan(t, s), 80, Selector{})
		if err != nil {
			t.Fatal(err)
		}
		after, err := s.Stop(t.Context(), target, tt.mode, 7*time.Second)
		if err != nil || len(after.Listeners) != 0 || !slices.Equal(docker.stopped, []string{"id-web"}) || docker.timeout != tt.want {
			t.Errorf("got %+v, %v, stopped %v with %v", after, err, docker.stopped, docker.timeout)
		}
		if len(sys.signals) != 0 {
			t.Error("a process was signalled")
		}
		if _, err := s.Stop(t.Context(), target, tt.mode, time.Second); !errors.Is(err, ErrTargetChanged) {
			t.Errorf("stopping again: %v", err)
		}
	}
}

func TestAmbiguityNamesEveryOwner(t *testing.T) {
	r := Result{Listeners: []Listener{listener(loop, 80, 102)}, Detached: []PublishedPort{published("db", wild4, 80)}}
	_, err := Choose(r, 80, Selector{})
	for _, want := range []string{"container db", "uid 102", "127.0.0.1"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %q", err, want)
		}
	}
}
