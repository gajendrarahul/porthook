// Package ports finds out what is using local network ports.
package ports

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/netip"
	"runtime"
	"slices"
	"time"
)

// ErrUnsupported means that ports cannot be inspected on this operating system.
var ErrUnsupported = errors.New("port inspection is not supported on this platform yet")

// NoUID is used where users have no numeric ID, as on Windows.
const NoUID = math.MaxUint32

// ElevatedHow says how to run a command with more rights on this system.
var ElevatedHow = elevatedHow(runtime.GOOS)

func elevatedHow(goos string) string {
	if goos == "windows" {
		return "as administrator"
	}
	return "with sudo"
}

// Protocol is a transport protocol.
type Protocol string

// Supported protocols.
const (
	TCP Protocol = "tcp"
	UDP Protocol = "udp"
)

// Reason explains why the owner of a socket is unknown.
type Reason string

const (
	// ReasonPermission means some processes could not be examined, so one of
	// them may be the owner.
	ReasonPermission Reason = "permission_denied"
	// ReasonNotVisible means every process was examined and none holds the
	// socket. It may belong to the kernel or to another namespace.
	ReasonNotVisible Reason = "no_visible_process"
)

// Process describes a process holding a socket. Fields that could not be read
// are zero.
type Process struct {
	PID        int
	ParentPID  int
	Name       string
	Executable string
	Args       []string // may contain secrets; see MaskArgs
	UID        uint32
	User       string
	StartedAt  time.Time
	StartToken uint64 // opaque; differs between processes that reuse a PID
	Service    string // the systemd service it belongs to, if any
	UserUnit   bool   // Service belongs to a user's own service manager
}

// Listener is a listening TCP socket or a bound, unconnected UDP socket.
type Listener struct {
	Protocol  Protocol
	Address   netip.Addr
	Port      uint16
	UID       uint32 // user that created the socket
	User      string
	Processes []Process
	Container *Container // set when Docker forwards this socket to a container
	Reason    Reason     // set only when the owner is unknown
}

// OwnerKind says what is known about the owner of a socket.
type OwnerKind string

// Kinds of owner.
const (
	OwnerProcess   OwnerKind = "process"
	OwnerContainer OwnerKind = "container"
	OwnerUnknown   OwnerKind = "unknown"
)

// Owner returns the kind of owner.
func (l Listener) Owner() OwnerKind {
	switch {
	case l.Container != nil:
		return OwnerContainer
	case len(l.Processes) > 0:
		return OwnerProcess
	default:
		return OwnerUnknown
	}
}

// Filter selects sockets. A nil slice matches everything.
type Filter struct {
	Ports     []uint16
	Protocols []Protocol
}

// Match reports whether a socket is selected.
func (f Filter) Match(p Protocol, port uint16) bool {
	return (f.Protocols == nil || slices.Contains(f.Protocols, p)) &&
		(f.Ports == nil || slices.Contains(f.Ports, port))
}

// Inspector reads sockets and their owners from the operating system. It may
// return several entries for the same endpoint.
type Inspector interface {
	Listeners(ctx context.Context, f Filter) ([]Listener, error)
}

// listeners returns matching listeners ordered by port. Sockets sharing an
// endpoint and a user, as with SO_REUSEPORT, are combined.
func listeners(ctx context.Context, in Inspector, f Filter) ([]Listener, error) {
	found, err := in.Listeners(ctx, f)
	if err != nil {
		return nil, err
	}
	type key struct {
		protocol Protocol
		address  netip.Addr
		port     uint16
		uid      uint32
	}
	index := make(map[key]int)
	var merged []Listener
	for _, l := range found {
		k := key{l.Protocol, l.Address, l.Port, l.UID}
		i, ok := index[k]
		if !ok {
			index[k] = len(merged)
			l.Processes = slices.Clone(l.Processes)
			merged = append(merged, l)
			continue
		}
		merged[i].Processes = append(merged[i].Processes, l.Processes...)
	}
	for i := range merged {
		l := &merged[i]
		l.Processes = orderProcesses(l.Processes)
		if len(l.Processes) > 0 {
			l.Reason = ""
		}
	}
	slices.SortFunc(merged, func(a, b Listener) int {
		return cmp.Or(
			cmp.Compare(a.Port, b.Port),
			cmp.Compare(a.Protocol, b.Protocol),
			a.Address.Compare(b.Address),
			cmp.Compare(a.UID, b.UID),
		)
	})
	return merged, nil
}

// orderProcesses removes duplicates and puts processes whose parent does not
// share the socket first. For a pre-forking server, that is the master.
func orderProcesses(ps []Process) []Process {
	slices.SortFunc(ps, func(a, b Process) int { return cmp.Compare(a.PID, b.PID) })
	ps = slices.CompactFunc(ps, func(a, b Process) bool { return a.PID == b.PID })
	holders := make(map[int]bool, len(ps))
	for _, p := range ps {
		holders[p.PID] = true
	}
	slices.SortStableFunc(ps, func(a, b Process) int {
		switch aChild, bChild := holders[a.ParentPID], holders[b.ParentPID]; {
		case aChild == bChild:
			return 0
		case aChild:
			return 1
		default:
			return -1
		}
	})
	return ps
}
