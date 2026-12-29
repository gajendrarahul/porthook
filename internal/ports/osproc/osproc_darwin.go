package osproc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gajendrarahul/porthook/internal/ports"
)

// lsof ships with macOS. The full path avoids running a different program.
const lsof = "/usr/sbin/lsof"

// zombie is SZOMB: a process that has exited but is not yet reaped.
const zombie = 5

// inspector combines two sources. The kernel's socket tables list every
// socket and its user, but not which processes hold it. lsof knows that, but
// says nothing about the processes of other users.
type inspector struct{}

func newSystem() ports.System { return inspector{} }

func (in inspector) Listeners(ctx context.Context, f ports.Filter) ([]ports.Listener, error) {
	var sockets []socket
	for protocol, name := range map[ports.Protocol]string{ports.TCP: "net.inet.tcp.pcblist_n", ports.UDP: "net.inet.udp.pcblist_n"} {
		data, err := unix.SysctlRaw(name)
		if err != nil {
			return nil, fmt.Errorf("read %s sockets: %w", protocol, err)
		}
		found, err := parseSockets(data, protocol, f)
		if err != nil {
			return nil, fmt.Errorf("read %s sockets: %w", protocol, err)
		}
		sockets = append(sockets, found...)
	}
	if len(sockets) == 0 {
		return nil, ctx.Err()
	}
	holders, err := socketHolders(ctx)
	if err != nil {
		return nil, err
	}

	userName := cached(lookupUser)
	self := uint32(os.Geteuid())
	processes := make(map[int]*ports.Process) // nil once known to have exited
	listeners := make([]ports.Listener, 0, len(sockets))
	for _, s := range sockets {
		l := ports.Listener{Protocol: s.protocol, Address: s.address, Port: s.port, UID: s.uid, User: userName(s.uid)}
		for _, pid := range holders[s.endpoint] {
			p, ok := processes[pid]
			if !ok {
				if p = in.process(pid); p != nil {
					p.User = userName(p.UID)
				}
				processes[pid] = p
			}
			if p != nil {
				l.Processes = append(l.Processes, *p)
			}
		}
		if len(l.Processes) == 0 {
			l.Reason = ports.ReasonNotVisible
			if self != 0 && s.uid != self {
				l.Reason = ports.ReasonPermission
			}
		}
		listeners = append(listeners, l)
	}
	return listeners, nil
}

// socketHolders asks lsof which processes hold listening or bound sockets.
func socketHolders(ctx context.Context) (map[endpoint][]int, error) {
	// -n and -P keep addresses and ports numeric. -w hides warnings.
	cmd := exec.CommandContext(ctx, lsof, "-nPw", "-iTCP", "-sTCP:LISTEN", "-iUDP", "-FpPtn")
	cmd.Env = []string{"LC_ALL=C"}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// lsof also exits with 1 when it finds nothing.
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1 || stderr.Len() > 0) {
		return nil, fmt.Errorf("find processes with lsof: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return parseLsof(stdout.String())
}

// process returns nil if the process no longer exists. Arguments of other
// users' processes stay empty.
func (inspector) process(pid int) *ports.Process {
	info, err := processInfo(pid)
	if err != nil || info == nil {
		return nil
	}
	start := info.Proc.P_starttime
	p := &ports.Process{
		PID: pid, ParentPID: int(info.Eproc.Ppid), UID: info.Eproc.Ucred.Uid,
		StartedAt: time.Unix(start.Unix()), StartToken: startToken(info),
	}
	if data, err := unix.SysctlRaw("kern.procargs2", pid); err == nil {
		p.Executable, p.Args = parseProcArgs(data)
	}
	comm, _, _ := bytes.Cut(info.Proc.P_comm[:], []byte{0})
	p.Name = displayName(string(comm), p.Executable, p.Args)
	return p
}

// processInfo returns nil if there is no such process.
func processInfo(pid int) (*unix.KinfoProc, error) {
	list, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if errors.Is(err, unix.ESRCH) || err == nil && len(list) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check process %d: %w", pid, err)
	}
	return &list[0], nil
}

func startToken(info *unix.KinfoProc) uint64 {
	start := info.Proc.P_starttime
	return uint64(start.Sec)*1e6 + uint64(start.Usec)
}

func (inspector) running(id ports.Identity) (bool, error) {
	info, err := processInfo(id.PID)
	if err != nil || info == nil {
		return false, err
	}
	return startToken(info) == id.StartToken && info.Proc.P_stat != zombie, nil
}

// Ancestors returns the processes that led to this one, nearest first.
func (inspector) Ancestors() ([]int, error) {
	var out []int
	for pid := os.Getppid(); pid > 0; {
		out = append(out, pid)
		info, err := processInfo(pid)
		if err != nil {
			return out, err
		}
		if info == nil {
			return out, fmt.Errorf("find parent processes: process %d has exited", pid)
		}
		pid = int(info.Eproc.Ppid)
	}
	return out, nil
}
