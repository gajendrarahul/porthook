package ports

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// Errors that callers tell apart. Messages wrap them with details.
var (
	ErrPermission    = errors.New("permission denied")
	ErrOwnerUnknown  = errors.New("the owner is unknown")
	ErrAmbiguous     = errors.New("more than one owner")
	ErrNotFound      = errors.New("not found on this port")
	ErrProtected     = errors.New("refusing to stop a protected process")
	ErrTargetChanged = errors.New("it is no longer running or no longer uses this port")
	ErrStillRunning  = errors.New("still running")
	// ErrForceOnly means that this system cannot ask a process to exit.
	ErrForceOnly = errors.New("Windows cannot ask a process to exit, only end it immediately")
	// ErrNoDocker means that Docker does not appear to be in use here.
	ErrNoDocker = errors.New("docker is not available")
)

const (
	dockerTimeout = 2 * time.Second
	// settleTime is how long a port may take to be released after its owner
	// has gone.
	settleTime     = 2 * time.Second
	settleInterval = 50 * time.Millisecond
)

// Identity distinguishes a process from a later one with the same PID.
type Identity struct {
	PID        int
	StartToken uint64
}

// Identity returns the identity of p.
func (p Process) Identity() Identity { return Identity{p.PID, p.StartToken} }

// StopMode says how to stop something.
type StopMode int

const (
	// Graceful asks a process to exit and lets it clean up.
	Graceful StopMode = iota
	// Force ends it at once.
	Force
)

// ProcessController stops processes.
type ProcessController interface {
	// Ancestors returns the processes that led to this one.
	Ancestors() ([]int, error)
	// Signal returns ErrTargetChanged if id is no longer running.
	Signal(id Identity, mode StopMode) error
	WaitExit(ctx context.Context, id Identity) error
}

// forceOnly is implemented by systems that may be unable to stop a process
// gracefully.
type forceOnly interface{ ForceOnly() bool }

// System is everything needed from the operating system.
type System interface {
	Inspector
	ProcessController
}

// Container is a running Docker container.
type Container struct {
	ID      string
	Name    string
	Image   string
	Project string // Docker Compose project, if any
}

// PublishedPort is a container port that Docker publishes on this machine.
type PublishedPort struct {
	Container     Container
	Protocol      Protocol
	Address       netip.Addr
	Port          uint16
	ContainerPort uint16
}

// ContainerSource lists and stops containers.
type ContainerSource interface {
	Published(ctx context.Context) ([]PublishedPort, error)
	// Stop lets a container exit within the timeout, after which Docker
	// itself ends it. A zero timeout ends it at once.
	Stop(ctx context.Context, containerID string, timeout time.Duration) error
}

// Service answers questions about ports and stops their owners.
type Service struct {
	System     System
	Containers ContainerSource // nil disables Docker
}

// Result is a snapshot of ports.
type Result struct {
	Listeners []Listener
	// Detached lists ports that Docker says it publishes, but for which no
	// matching socket exists here.
	Detached []PublishedPort
	// DockerErr explains why containers are missing. It does not make the
	// rest of the result invalid.
	DockerErr error
}

// Scan takes a snapshot of the ports selected by f.
func (s Service) Scan(ctx context.Context, f Filter) (Result, error) {
	found, err := listeners(ctx, s.System, f)
	if err != nil {
		return Result{}, err
	}
	r := Result{Listeners: found}
	if s.Containers == nil {
		return r, nil
	}
	dctx, cancel := context.WithTimeout(ctx, dockerTimeout)
	defer cancel()
	published, err := s.Containers.Published(dctx)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		r.DockerErr = err
		return r, nil
	}
	r.Detached = attribute(r.Listeners, slices.DeleteFunc(published, func(p PublishedPort) bool {
		return !f.Match(p.Protocol, p.Port)
	}))
	return r, nil
}

// attribute assigns containers to the listeners Docker created for them and
// returns the published ports that match none. A matching port number alone
// proves nothing: a host process can hold a port that Docker also claims.
func attribute(ls []Listener, published []PublishedPort) (detached []PublishedPort) {
	for _, p := range published {
		matched := false
		for i := range ls {
			if forwards(ls[i], p) {
				c := p.Container
				ls[i].Container, ls[i].Reason, matched = &c, "", true
			}
		}
		if matched {
			continue
		}
		// Docker reports one entry for IPv4 and another for IPv6.
		if !slices.ContainsFunc(detached, func(d PublishedPort) bool {
			return d.Container.ID == p.Container.ID && d.Protocol == p.Protocol && d.Port == p.Port &&
				d.Address.IsUnspecified() && p.Address.IsUnspecified()
		}) {
			detached = append(detached, p)
		}
	}
	slices.SortStableFunc(detached, func(a, b PublishedPort) int { return cmp.Compare(a.Port, b.Port) })
	return detached
}

// forwards reports whether listener l is Docker's own socket for p.
func forwards(l Listener, p PublishedPort) bool {
	if l.Protocol != p.Protocol || l.Port != p.Port {
		return false
	}
	// One IPv6 wildcard socket can serve both address families.
	bothWildcard := l.Address.IsUnspecified() && p.Address.IsUnspecified()
	if !bothWildcard && l.Address != p.Address {
		return false
	}
	if len(l.Processes) > 0 {
		return !slices.ContainsFunc(l.Processes, func(p Process) bool { return !isForwarder(p) })
	}
	// The process is hidden. Docker's forwarders run as root, and rootless
	// ones would be visible to the user running them.
	return l.UID == 0
}

// isForwarder recognises the programs that Docker listens with.
func isForwarder(p Process) bool {
	switch strings.TrimSuffix(p.Name, ".exe") {
	case "docker-proxy", "docker-desktop-user-distro", "com.docker.backend", "rootlesskit", "vpnkit-bridge":
		return true
	}
	return false
}

func isDockerDaemon(p Process) bool {
	return isForwarder(p) || p.Name == "dockerd" || p.Name == "containerd"
}

// Target is one thing that can be stopped to free a port. Exactly one of
// Process and Container is set.
type Target struct {
	Port      uint16
	Protocols []Protocol
	Process   *Process
	Container *Container
	Listeners []Listener // sockets it holds on this port
}

// Detached reports whether stopping the target frees no socket on this
// machine, because Docker publishes the port elsewhere.
func (t Target) Detached() bool { return len(t.Listeners) == 0 }

// Selector narrows down the choice of target. Zero fields are ignored.
type Selector struct {
	PID       int
	Container string // name, or the start of an ID
}

// Choose finds the one target on a port that the selector allows. It never
// guesses: if several owners are possible, it returns ErrAmbiguous.
func Choose(r Result, port uint16, sel Selector) (Target, error) {
	var targets []Target
	var unknown []Listener
	add := func(l *Listener, protocol Protocol, p *Process, c *Container) {
		i := slices.IndexFunc(targets, func(t Target) bool {
			return p != nil && t.Process != nil && t.Process.PID == p.PID ||
				c != nil && t.Container != nil && t.Container.ID == c.ID
		})
		if i < 0 {
			targets = append(targets, Target{Port: port, Process: p, Container: c})
			i = len(targets) - 1
		}
		t := &targets[i]
		if !slices.Contains(t.Protocols, protocol) {
			t.Protocols = append(t.Protocols, protocol)
		}
		if l != nil {
			t.Listeners = append(t.Listeners, *l)
		}
	}

	holders := make(map[int]bool)
	for _, l := range r.Listeners {
		if l.Port == port && l.Container == nil {
			for _, p := range l.Processes {
				holders[p.PID] = true
			}
		}
	}
	for _, l := range r.Listeners {
		switch {
		case l.Port != port:
		case l.Container != nil:
			add(&l, l.Protocol, nil, l.Container)
		case len(l.Processes) == 0:
			unknown = append(unknown, l)
		default:
			for _, p := range l.Processes {
				// Workers stop with their parent, so offer them only by PID.
				if p.PID == sel.PID || !holders[p.ParentPID] {
					add(&l, l.Protocol, &p, nil)
				}
			}
		}
	}
	for _, d := range r.Detached {
		if d.Port == port {
			add(nil, d.Protocol, nil, &d.Container)
		}
	}

	if sel != (Selector{}) {
		targets = slices.DeleteFunc(targets, func(t Target) bool { return !sel.matches(t) })
		unknown = nil
	}
	switch {
	case len(targets)+len(unknown) > 1:
		return Target{}, fmt.Errorf("port %d has %w: %s", port, ErrAmbiguous, describe(targets, unknown))
	case len(targets) == 1:
		return targets[0], nil
	case len(unknown) == 1:
		return Target{}, fmt.Errorf("cannot stop what is using port %d: %w (socket user: %s)", port, ErrOwnerUnknown, userOf(unknown[0]))
	case sel.PID != 0:
		return Target{}, fmt.Errorf("process %d was %w (%d)", sel.PID, ErrNotFound, port)
	case sel.Container != "":
		return Target{}, fmt.Errorf("container %q was %w (%d)", sel.Container, ErrNotFound, port)
	default:
		return Target{}, fmt.Errorf("nothing to stop: a listener was %w (%d)", ErrNotFound, port)
	}
}

func (s Selector) matches(t Target) bool {
	if s.PID != 0 {
		return t.Process != nil && t.Process.PID == s.PID
	}
	return t.Container != nil && (t.Container.Name == s.Container || strings.HasPrefix(t.Container.ID, s.Container))
}

func describe(targets []Target, unknown []Listener) string {
	var parts []string
	for _, t := range targets {
		parts = append(parts, t.String())
	}
	for _, l := range unknown {
		parts = append(parts, fmt.Sprintf("an unknown process of user %s on %s", userOf(l), l.Address))
	}
	return strings.Join(parts, "; ")
}

// String names the target. The name is untrusted text.
func (t Target) String() string {
	switch {
	case t.Process != nil:
		return fmt.Sprintf("process %d (%s)", t.Process.PID, t.Process.Name)
	case t.Container != nil:
		return fmt.Sprintf("container %s", t.Container.Name)
	default:
		return "nothing"
	}
}

func userOf(l Listener) string {
	if l.User != "" {
		return l.User
	}
	return fmt.Sprintf("uid %d", l.UID)
}

// Check returns ErrProtected if t must not be stopped, and ErrForceOnly if it
// cannot be stopped gracefully here.
func (s Service) Check(t Target, mode StopMode) error {
	if t.Process == nil {
		return nil
	}
	ancestors, err := s.System.Ancestors()
	if err != nil {
		return err
	}
	switch {
	case t.Process.PID <= 1:
		return fmt.Errorf("%w: %s is the system's first process", ErrProtected, t)
	case isDockerDaemon(*t.Process):
		return fmt.Errorf("%w: %s is part of Docker; stop the container instead", ErrProtected, t)
	case slices.Contains(ancestors, t.Process.PID):
		return fmt.Errorf("%w: %s is running this command", ErrProtected, t)
	}
	if limited, ok := s.System.(forceOnly); ok && limited.ForceOnly() && mode != Force {
		return fmt.Errorf("%s: %w", t, ErrForceOnly)
	}
	return nil
}

// Stop stops a target that the user has confirmed, after checking that it is
// unchanged. It returns what is using the port afterwards. If a graceful stop
// takes longer than timeout, it returns ErrStillRunning and does nothing more.
func (s Service) Stop(ctx context.Context, t Target, mode StopMode, timeout time.Duration) (Result, error) {
	if err := s.Check(t, mode); err != nil {
		return Result{}, err
	}
	filter := Filter{Ports: []uint16{t.Port}, Protocols: t.Protocols}
	now, err := s.Scan(ctx, filter)
	if err != nil {
		return Result{}, err
	}
	if t.Container != nil && now.DockerErr != nil {
		return Result{}, now.DockerErr
	}
	if !uses(now, t) {
		return Result{}, fmt.Errorf("%s was not stopped: %w", t, ErrTargetChanged)
	}

	if t.Container != nil {
		if mode == Force {
			timeout = 0
		}
		err = s.Containers.Stop(ctx, t.Container.ID, timeout)
	} else {
		err = s.stopProcess(ctx, t.Process.Identity(), mode, timeout)
	}
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", t, err)
	}
	return s.settle(ctx, t, filter)
}

func (s Service) stopProcess(ctx context.Context, id Identity, mode StopMode, timeout time.Duration) error {
	if err := s.System.Signal(id, mode); err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := s.System.WaitExit(wctx, id)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return fmt.Errorf("%w after %s", ErrStillRunning, timeout)
	}
	return err
}

// settle scans until the target's sockets are gone or settleTime has passed.
func (s Service) settle(ctx context.Context, t Target, f Filter) (Result, error) {
	deadline := time.Now().Add(settleTime)
	for {
		r, err := s.Scan(ctx, f)
		if err != nil || len(r.Listeners) == 0 && len(r.Detached) == 0 {
			return r, err
		}
		// Anything left is worth reporting only once it is stable. A target
		// with no socket here changes nothing locally, so do not wait.
		if time.Now().After(deadline) || t.Detached() && !uses(r, t) {
			return r, nil
		}
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-time.After(settleInterval):
		}
	}
}

// uses reports whether the same target is still present in a snapshot.
func uses(r Result, t Target) bool {
	if t.Container != nil {
		return slices.ContainsFunc(r.Detached, func(d PublishedPort) bool { return d.Container.ID == t.Container.ID }) ||
			slices.ContainsFunc(r.Listeners, func(l Listener) bool {
				return l.Container != nil && l.Container.ID == t.Container.ID
			})
	}
	return slices.ContainsFunc(r.Listeners, func(l Listener) bool {
		return slices.ContainsFunc(l.Processes, func(p Process) bool { return p.Identity() == t.Process.Identity() })
	})
}
