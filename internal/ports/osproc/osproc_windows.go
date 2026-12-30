package osproc

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/gajendrarahul/porthook/internal/ports"
)

var (
	iphlpapi             = windows.NewLazySystemDLL("iphlpapi.dll")
	getExtendedTCPTable  = iphlpapi.NewProc("GetExtendedTcpTable")
	getExtendedUDPTable  = iphlpapi.NewProc("GetExtendedUdpTable")
	isProcessCriticalAPI = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessCritical")
)

// Table classes: listening TCP sockets and all UDP sockets, with their owners.
const (
	tcpTableOwnerPIDListener = 3
	udpTableOwnerPID         = 1
)

// inspector uses the IP Helper API, which names the owner of every socket.
type inspector struct{}

func newSystem() ports.System { return inspector{} }

// ForceOnly reports that Windows has no general way to ask a process to exit.
func (inspector) ForceOnly() bool { return true }

func (in inspector) Listeners(ctx context.Context, f ports.Filter) ([]ports.Listener, error) {
	var sockets []socket
	for _, t := range []struct {
		api    *windows.LazyProc
		family uint32
		class  uint32
		layout rowLayout
	}{
		{getExtendedTCPTable, windows.AF_INET, tcpTableOwnerPIDListener, tcp4Row},
		{getExtendedTCPTable, windows.AF_INET6, tcpTableOwnerPIDListener, tcp6Row},
		{getExtendedUDPTable, windows.AF_INET, udpTableOwnerPID, udp4Row},
		{getExtendedUDPTable, windows.AF_INET6, udpTableOwnerPID, udp6Row},
	} {
		data, err := readTable(t.api, t.family, t.class)
		if err != nil {
			return nil, fmt.Errorf("read %s sockets: %w", t.layout.protocol, err)
		}
		found, err := t.layout.parse(data, f)
		if err != nil {
			return nil, err
		}
		sockets = append(sockets, found...)
	}
	if len(sockets) == 0 {
		return nil, ctx.Err()
	}
	entries, err := processEntries()
	if err != nil {
		return nil, err
	}
	processes := make(map[uint32]*ports.Process) // nil if there is no such process
	listeners := make([]ports.Listener, 0, len(sockets))
	for _, s := range sockets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p, ok := processes[s.pid]
		if !ok {
			if e, exists := entries[s.pid]; exists {
				p = describe(e)
			}
			processes[s.pid] = p
		}
		l := ports.Listener{Protocol: s.protocol, Address: s.address, Port: s.port, UID: ports.NoUID}
		if p != nil {
			l.Processes, l.User = []ports.Process{*p}, p.User
		} else {
			l.Reason = ports.ReasonNotVisible
		}
		listeners = append(listeners, l)
	}
	return listeners, nil
}

func readTable(api *windows.LazyProc, family, class uint32) ([]byte, error) {
	size := uint32(16 << 10)
	for range 10 { // the table may grow between calls
		buf := make([]byte, size)
		r, _, _ := api.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, uintptr(family), uintptr(class), 0)
		switch err := windows.Errno(r); err {
		case windows.ERROR_SUCCESS:
			return buf, nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
			size += size / 4
		default:
			return nil, err
		}
	}
	return nil, errors.New("the socket table keeps growing")
}

type socket struct {
	protocol ports.Protocol
	address  netip.Addr
	port     uint16
	pid      uint32
}

// rowLayout gives the positions of fields in the rows of a table, which starts
// with the number of rows.
type rowLayout struct {
	protocol                   ports.Protocol
	size, addr, addrSize, port int
	pid                        int
}

var (
	tcp4Row = rowLayout{ports.TCP, 24, 4, 4, 8, 20}   // MIB_TCPROW_OWNER_PID
	tcp6Row = rowLayout{ports.TCP, 56, 0, 16, 20, 52} // MIB_TCP6ROW_OWNER_PID
	udp4Row = rowLayout{ports.UDP, 12, 0, 4, 4, 8}    // MIB_UDPROW_OWNER_PID
	udp6Row = rowLayout{ports.UDP, 28, 0, 16, 20, 24} // MIB_UDP6ROW_OWNER_PID
)

func (l rowLayout) parse(data []byte, f ports.Filter) ([]socket, error) {
	if len(data) < 4 {
		return nil, errors.New("the socket table is too short")
	}
	count := int(binary.NativeEndian.Uint32(data))
	rows := data[4:]
	if count > len(rows)/l.size {
		return nil, errors.New("the socket table is incomplete")
	}
	var out []socket
	for i := range count {
		row := rows[i*l.size:]
		port := binary.BigEndian.Uint16(row[l.port:])
		if !f.Match(l.protocol, port) {
			continue
		}
		addr, _ := netip.AddrFromSlice(row[l.addr : l.addr+l.addrSize]) // the size is valid
		out = append(out, socket{l.protocol, addr.Unmap(), port, binary.NativeEndian.Uint32(row[l.pid:])})
	}
	return out, nil
}

// processEntries lists all processes. Names and parents need no permission.
func processEntries() (map[uint32]windows.ProcessEntry32, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()
	out := make(map[uint32]windows.ProcessEntry32)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(snapshot, &e); err == nil; err = windows.Process32Next(snapshot, &e) {
		out[e.ProcessID] = e
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	return out, nil
}

// describe leaves what it may not read empty.
func describe(e windows.ProcessEntry32) *ports.Process {
	p := &ports.Process{PID: int(e.ProcessID), ParentPID: int(e.ParentProcessID), Name: windows.UTF16ToString(e.ExeFile[:]), UID: ports.NoUID}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, e.ProcessID)
	if err != nil {
		return p
	}
	defer func() { _ = windows.CloseHandle(h) }()
	if created, err := creationTime(h); err == nil {
		p.StartToken, p.StartedAt = token(created), time.Unix(0, created.Nanoseconds())
	}
	path := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(path))
	if err := windows.QueryFullProcessImageName(h, 0, &path[0], &size); err == nil {
		p.Executable = windows.UTF16ToString(path[:size])
		if p.Name == "" {
			p.Name = filepath.Base(p.Executable)
		}
	}
	p.User = processUser(h)
	p.Args = processArgs(h)
	return p
}

func creationTime(h windows.Handle) (windows.Filetime, error) {
	var created, exited, kernel, user windows.Filetime
	err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user)
	return created, err
}

func token(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }

func processUser(h windows.Handle) string {
	var t windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &t) != nil {
		return ""
	}
	defer func() { _ = t.Close() }()
	u, err := t.GetTokenUser()
	if err != nil {
		return ""
	}
	name, domain, _, err := u.User.Sid.LookupAccount("")
	if err != nil {
		return u.User.Sid.String()
	}
	return domain + `\` + name
}

func processArgs(h windows.Handle) []string {
	size := uint32(1 << 10)
	for range 4 {
		// The text follows the structure in the same buffer.
		buf := make([]uint64, (size+7)/8) // aligned for the structure
		err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)*8), &size)
		if errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) || errors.Is(err, windows.STATUS_BUFFER_TOO_SMALL) || errors.Is(err, windows.STATUS_BUFFER_OVERFLOW) {
			continue
		}
		if err != nil {
			return nil
		}
		line := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0])).String()
		args, err := windows.DecomposeCommandLine(line)
		if err != nil {
			return nil
		}
		return args
	}
	return nil
}

// open returns a handle to a process after checking its identity. While the
// handle is open, Windows does not reuse the PID.
func open(id ports.Identity, access uint32) (windows.Handle, error) {
	h, err := windows.OpenProcess(access|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(id.PID))
	switch {
	case errors.Is(err, windows.ERROR_INVALID_PARAMETER):
		return 0, ports.ErrTargetChanged // no such process
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return 0, fmt.Errorf("open process %d: %w", id.PID, ports.ErrPermission)
	case err != nil:
		return 0, fmt.Errorf("open process %d: %w", id.PID, err)
	}
	created, err := creationTime(h)
	if err == nil && token(created) == id.StartToken {
		// A process that has exited exists until its last handle is closed.
		var state uint32
		if state, err = windows.WaitForSingleObject(h, 0); err == nil && state == uint32(windows.WAIT_TIMEOUT) {
			return h, nil
		}
	}
	_ = windows.CloseHandle(h)
	if err != nil {
		return 0, fmt.Errorf("check process %d: %w", id.PID, err)
	}
	return 0, ports.ErrTargetChanged
}

// Signal ends a process. It refuses processes that Windows cannot run without.
func (inspector) Signal(id ports.Identity, mode ports.StopMode) error {
	if mode != ports.Force {
		return ports.ErrForceOnly
	}
	h, err := open(id, windows.PROCESS_TERMINATE)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	critical, err := handleIsCritical(h)
	if err != nil {
		return fmt.Errorf("check process %d: %w", id.PID, err)
	}
	if critical {
		return fmt.Errorf("%w: ending process %d would crash Windows", ports.ErrProtected, id.PID)
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			err = ports.ErrPermission
		}
		return fmt.Errorf("stop process %d: %w", id.PID, err)
	}
	return nil
}

func handleIsCritical(h windows.Handle) (bool, error) {
	var critical int32
	if ok, _, err := isProcessCriticalAPI.Call(uintptr(h), uintptr(unsafe.Pointer(&critical))); ok == 0 {
		return false, err
	}
	return critical != 0, nil
}

// WaitExit returns nil once the process has exited, or the context's error.
func (inspector) WaitExit(ctx context.Context, id ports.Identity) error {
	return poll(ctx, func() (bool, error) {
		h, err := open(id, 0)
		if errors.Is(err, ports.ErrTargetChanged) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, windows.CloseHandle(h)
	})
}

// Ancestors returns the processes that led to this one, nearest first.
// Windows keeps the PID of a parent that has exited, and may give it to an
// unrelated process, so a later process is not an ancestor.
func (inspector) Ancestors() ([]int, error) {
	entries, err := processEntries()
	if err != nil {
		return nil, err
	}
	var out []int
	seen := map[uint32]bool{}
	pid := uint32(os.Getpid())
	started := describe(entries[pid]).StartToken
	for !seen[pid] {
		seen[pid] = true
		parent, ok := entries[entries[pid].ParentProcessID]
		if !ok || parent.ProcessID == 0 {
			break
		}
		// An unknown start time is 0, which keeps the process in the list: it
		// is safer to protect too much.
		began := describe(parent).StartToken
		if began > started {
			break
		}
		if began != 0 {
			started = began
		}
		pid = parent.ProcessID
		out = append(out, int(pid))
	}
	return out, nil
}
