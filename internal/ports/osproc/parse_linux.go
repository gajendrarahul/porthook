package osproc

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gajendrarahul/porthook/internal/ports"
)

// Socket states from the kernel's include/net/tcp_states.h.
const (
	stateListen = "0A"
	stateClose  = "07" // for UDP: bound but not connected
)

// commLimit is how much of a process name the kernel keeps.
const commLimit = 15

type socket struct {
	protocol ports.Protocol
	address  netip.Addr
	port     uint16
	uid      uint32
	inode    uint64
}

// parseSockets reads a /proc/net table and keeps listening or bound sockets
// that match the filter.
func parseSockets(r io.Reader, protocol ports.Protocol, f ports.Filter) ([]socket, error) {
	state := stateListen
	if protocol == ports.UDP {
		state = stateClose
	}
	var out []socket
	sc := bufio.NewScanner(r)
	sc.Scan() // column titles
	for sc.Scan() {
		// sl local remote st tx:rx tr:when retrnsmt uid timeout inode ...
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 {
			return nil, fmt.Errorf("unexpected line %q", sc.Text())
		}
		if fields[3] != state {
			continue
		}
		ap, err := parseEndpoint(fields[1])
		if err != nil {
			return nil, err
		}
		if !f.Match(protocol, ap.Port()) {
			continue
		}
		uid, err := strconv.ParseUint(fields[7], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("parse socket user: %w", err)
		}
		inode, err := strconv.ParseUint(fields[9], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse socket inode: %w", err)
		}
		out = append(out, socket{protocol, ap.Addr(), ap.Port(), uint32(uid), inode})
	}
	return out, sc.Err()
}

// parseEndpoint decodes "0100007F:0CEA". The kernel prints an address as
// 32-bit words in the machine's own byte order.
func parseEndpoint(s string) (netip.AddrPort, error) {
	host, portHex, ok := strings.Cut(s, ":")
	raw, err := hex.DecodeString(host)
	if !ok || err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.AddrPort{}, fmt.Errorf("unexpected socket address %q", s)
	}
	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("unexpected socket port %q", s)
	}
	for word := range slices.Chunk(raw, 4) {
		binary.NativeEndian.PutUint32(word, binary.BigEndian.Uint32(word))
	}
	addr, _ := netip.AddrFromSlice(raw) // the length was checked above
	return netip.AddrPortFrom(addr.Unmap(), uint16(port)), nil
}

// socketInode extracts N from the descriptor link "socket:[N]".
func socketInode(link string) (uint64, bool) {
	s, ok := strings.CutPrefix(link, "socket:[")
	if !ok {
		return 0, false
	}
	s, ok = strings.CutSuffix(s, "]")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

type stat struct {
	comm       string
	state      string // "Z" once it has exited but is not yet reaped
	parent     int
	startTicks uint64 // since boot
}

// parseStat reads /proc/<pid>/stat. The name is in parentheses but may itself
// contain spaces and parentheses.
func parseStat(s string) (stat, error) {
	open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || end < open {
		return stat{}, errors.New("process name not found")
	}
	// fields[0] is field 3 in proc(5).
	fields := strings.Fields(s[end+1:])
	if len(fields) < 20 {
		return stat{}, errors.New("too few process fields")
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return stat{}, fmt.Errorf("parse parent process: %w", err)
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return stat{}, fmt.Errorf("parse start time: %w", err)
	}
	return stat{s[open+1 : end], fields[0], parent, start}, nil
}

// parseUID returns the effective user from /proc/<pid>/status.
func parseUID(status string) (uint32, bool) {
	for line := range strings.Lines(status) {
		rest, ok := strings.CutPrefix(line, "Uid:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest) // real, effective, saved, filesystem
		if len(fields) < 2 {
			return 0, false
		}
		uid, err := strconv.ParseUint(fields[1], 10, 32)
		return uint32(uid), err == nil
	}
	return 0, false
}

// parseService finds the systemd service in /proc/<pid>/cgroup. Programs
// started from a terminal are in a scope and have none.
func parseService(cgroup string) (name string, userUnit bool) {
	for line := range strings.Lines(cgroup) {
		path, ok := strings.CutPrefix(strings.TrimSpace(line), "0::")
		if !ok {
			continue
		}
		for part := range strings.SplitSeq(path, "/") {
			switch {
			case strings.HasPrefix(part, "user@") && strings.HasSuffix(part, ".service"):
				name, userUnit = "", true // the user's manager itself
			case strings.HasSuffix(part, ".service"):
				name = part
			}
		}
	}
	return name, userUnit && name != ""
}

func parseCmdline(s string) []string {
	s = strings.TrimRight(s, "\x00")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\x00")
}

func parseBootTime(stat string) time.Time {
	for line := range strings.Lines(stat) {
		if rest, ok := strings.CutPrefix(line, "btime "); ok {
			if sec, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64); err == nil {
				return time.Unix(sec, 0)
			}
		}
	}
	return time.Time{}
}

// displayName picks the most recognisable name. The kernel's name is best for
// scripts such as gunicorn, whose executable is just "python3", but some
// runtimes replace it: Node.js reports "MainThread". So the kernel's name is
// used only if the executable or the start of the command line confirms it.
func displayName(comm, executable string, args []string) string {
	if executable == "" {
		return comm
	}
	base := filepath.Base(strings.TrimSuffix(executable, " (deleted)"))
	candidates := []string{base}
	for _, arg := range args[:min(2, len(args))] {
		candidates = append(candidates, filepath.Base(arg))
	}
	for _, c := range candidates {
		if comm == c || len(comm) == commLimit && strings.HasPrefix(c, comm) {
			return c
		}
	}
	return base
}
