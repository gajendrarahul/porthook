package osproc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gajendrarahul/porthook/internal/ports"
)

// ticksPerSecond is USER_HZ, which is 100 on every architecture Go supports.
const ticksPerSecond = 100

// inspector reads procfs. It sees only the current network namespace.
type inspector struct {
	root     string // normally /proc
	userName func(uid uint32) string
}

func newSystem() ports.System {
	return inspector{root: "/proc", userName: lookupUser}
}

func lookupUser(uid uint32) string {
	u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return "" // callers still have the numeric ID
	}
	return u.Username
}

func (in inspector) Listeners(ctx context.Context, f ports.Filter) ([]ports.Listener, error) {
	sockets, err := in.sockets(f)
	if err != nil || len(sockets) == 0 {
		return nil, err
	}
	wanted := make(map[uint64]bool, len(sockets))
	for _, s := range sockets {
		if s.inode != 0 {
			wanted[s.inode] = true
		}
	}
	holders, denied, err := in.holders(ctx, wanted)
	if err != nil {
		return nil, err
	}

	users := make(map[uint32]string)
	userName := func(uid uint32) string {
		name, ok := users[uid]
		if !ok {
			name = in.userName(uid)
			users[uid] = name
		}
		return name
	}
	boot := in.bootTime()
	processes := make(map[int]*ports.Process) // nil once known to have exited
	listeners := make([]ports.Listener, 0, len(sockets))
	for _, s := range sockets {
		l := ports.Listener{
			Protocol: s.protocol, Address: s.address, Port: s.port,
			UID: s.uid, User: userName(s.uid),
		}
		for _, pid := range holders[s.inode] {
			p, ok := processes[pid]
			if !ok {
				p = in.process(pid, boot)
				if p != nil {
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
			if denied {
				l.Reason = ports.ReasonPermission
			}
		}
		listeners = append(listeners, l)
	}
	return listeners, nil
}

func (in inspector) sockets(f ports.Filter) ([]socket, error) {
	var all []socket
	for _, table := range []struct {
		name     string
		protocol ports.Protocol
	}{{"tcp", ports.TCP}, {"tcp6", ports.TCP}, {"udp", ports.UDP}, {"udp6", ports.UDP}} {
		file, err := os.Open(filepath.Join(in.root, "net", table.name))
		if errors.Is(err, fs.ErrNotExist) && strings.HasSuffix(table.name, "6") {
			continue // IPv6 is disabled
		}
		if err != nil {
			return nil, fmt.Errorf("read sockets: %w", err)
		}
		found, err := parseSockets(file, table.protocol, f)
		_ = file.Close() // opened only for reading
		if err != nil {
			return nil, fmt.Errorf("read %s sockets: %w", table.name, err)
		}
		all = append(all, found...)
	}
	return all, nil
}

// holders maps each wanted socket inode to the processes that have it open.
// denied reports whether any process could not be examined.
func (in inspector) holders(ctx context.Context, wanted map[uint64]bool) (byInode map[uint64][]int, denied bool, err error) {
	entries, err := os.ReadDir(in.root)
	if err != nil {
		return nil, false, fmt.Errorf("list processes: %w", err)
	}
	byInode = make(map[uint64][]int)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		inodes, err := in.socketsOf(pid, wanted)
		switch {
		case errors.Is(err, fs.ErrPermission):
			denied = true
		case err != nil && !exited(err):
			return nil, false, fmt.Errorf("examine process %d: %w", pid, err)
		}
		for inode := range inodes {
			byInode[inode] = append(byInode[inode], pid)
		}
	}
	return byInode, denied, nil
}

func (in inspector) socketsOf(pid int, wanted map[uint64]bool) (map[uint64]bool, error) {
	dir, err := os.Open(in.path(pid, "fd"))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	var found map[uint64]bool
	for _, name := range names {
		target, err := os.Readlink(filepath.Join(dir.Name(), name))
		if err != nil {
			if exited(err) {
				continue // this descriptor was closed
			}
			return found, err
		}
		if inode, ok := socketInode(target); ok && wanted[inode] {
			if found == nil {
				found = make(map[uint64]bool)
			}
			found[inode] = true
		}
	}
	return found, nil
}

// process returns nil if the process no longer exists. Other unreadable
// details are left empty.
func (in inspector) process(pid int, boot time.Time) *ports.Process {
	data, err := os.ReadFile(in.path(pid, "stat"))
	if err != nil {
		return nil
	}
	st, err := parseStat(string(data))
	if err != nil {
		return nil
	}
	p := &ports.Process{PID: pid, ParentPID: st.parent, StartToken: st.startTicks}
	if !boot.IsZero() {
		p.StartedAt = boot.Add(time.Duration(st.startTicks) * (time.Second / ticksPerSecond))
	}
	if data, err := os.ReadFile(in.path(pid, "status")); err == nil {
		p.UID, _ = parseUID(string(data))
	}
	if data, err := os.ReadFile(in.path(pid, "cmdline")); err == nil {
		p.Args = parseCmdline(string(data))
	}
	if data, err := os.ReadFile(in.path(pid, "cgroup")); err == nil {
		p.Service, p.UserUnit = parseService(string(data))
	}
	p.Executable, _ = os.Readlink(in.path(pid, "exe")) // needs the same user or root
	p.Name = displayName(st.comm, p.Executable, p.Args)
	return p
}

func (in inspector) bootTime() time.Time {
	data, err := os.ReadFile(filepath.Join(in.root, "stat"))
	if err != nil {
		return time.Time{}
	}
	return parseBootTime(string(data))
}

func (in inspector) path(pid int, name string) string {
	return filepath.Join(in.root, strconv.Itoa(pid), name)
}

// exited reports whether err means that a process or descriptor went away
// while it was being read.
func exited(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}
