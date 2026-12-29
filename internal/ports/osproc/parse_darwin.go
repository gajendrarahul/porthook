package osproc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/gajendrarahul/porthook/internal/ports"
)

// The tables consist of a header, then for each socket several records, then a
// trailer. Every record starts with its length and kind and is padded to 8
// bytes. The offsets below come from xinpcb_n and xsocket_n in Apple's
// published kernel source (in_pcb.h and socketvar.h).
const (
	tableHeaderSize = 24

	kindSocket = 0x1  // XSO_SOCKET
	kindPCB    = 0x10 // XSO_INPCB

	pcbForeignPort = 16
	pcbLocalPort   = 18
	pcbVersion     = 44
	pcbLocalAddr   = 64 // 16 bytes; an IPv4 address uses the last 4
	pcbMinSize     = 80
	versionIPv6    = 0x2

	socketOptions = 20
	socketUID     = 64
	socketMinSize = 68
	listening     = 0x2 // SO_ACCEPTCONN
)

type endpoint struct {
	protocol ports.Protocol
	address  netip.Addr
	port     uint16
}

type socket struct {
	endpoint
	uid uint32
}

// parseSockets keeps listening TCP sockets and bound, unconnected UDP sockets
// that match the filter.
func parseSockets(data []byte, protocol ports.Protocol, f ports.Filter) ([]socket, error) {
	if len(data) < tableHeaderSize {
		return nil, errors.New("the socket table is too short")
	}
	var out []socket
	var pcb []byte // describes the socket whose records are being read
	for rest := data[tableHeaderSize:]; len(rest) >= 8; {
		size := int(binary.NativeEndian.Uint32(rest))
		if size == tableHeaderSize {
			break // the trailer
		}
		if size < 8 || size > len(rest) {
			return nil, fmt.Errorf("unexpected record of %d bytes in the socket table", size)
		}
		record := rest[:size]
		rest = rest[min((size+7)&^7, len(rest)):]
		switch kind := binary.NativeEndian.Uint32(record[4:]); {
		case kind == kindPCB:
			if size < pcbMinSize {
				return nil, errors.New("unexpected record in the socket table")
			}
			pcb = record
		case kind == kindSocket && pcb != nil:
			if size < socketMinSize {
				return nil, errors.New("unexpected record in the socket table")
			}
			local := binary.BigEndian.Uint16(pcb[pcbLocalPort:])
			options := binary.NativeEndian.Uint32(record[socketOptions:])
			wanted := options&listening != 0
			if protocol == ports.UDP {
				wanted = local != 0 && binary.BigEndian.Uint16(pcb[pcbForeignPort:]) == 0
			}
			if wanted && f.Match(protocol, local) {
				var addr netip.Addr
				if raw := pcb[pcbLocalAddr : pcbLocalAddr+16]; pcb[pcbVersion]&versionIPv6 != 0 {
					addr = netip.AddrFrom16([16]byte(raw))
				} else {
					addr = netip.AddrFrom4([4]byte(raw[12:]))
				}
				out = append(out, socket{endpoint{protocol, plain(addr), local}, binary.NativeEndian.Uint32(record[socketUID:])})
			}
			pcb = nil
		}
	}
	return out, nil
}

// plain removes the network interface from a link-local address. The kernel
// keeps it in the second pair of bytes.
func plain(a netip.Addr) netip.Addr {
	a = a.Unmap().WithZone("")
	if a.Is6() && a.IsLinkLocalUnicast() {
		raw := a.As16()
		raw[2], raw[3] = 0, 0
		a = netip.AddrFrom16(raw)
	}
	return a
}

// parseLsof reads the output of lsof -F: one field per line, starting with a
// letter that says which. "p" begins a process and "f" one of its files.
func parseLsof(s string) (map[endpoint][]int, error) {
	out := make(map[endpoint][]int)
	var pid int
	var protocol ports.Protocol
	var v6 bool
	for line := range strings.Lines(s) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			continue
		}
		value := line[1:]
		switch line[0] {
		case 'p':
			n, err := strconv.Atoi(value)
			if err != nil {
				return nil, fmt.Errorf("unexpected process %q from lsof", value)
			}
			pid = n
		case 'f':
			protocol, v6 = "", false
		case 't':
			v6 = value == "IPv6"
		case 'P':
			protocol = ports.Protocol(strings.ToLower(value))
		case 'n':
			e, ok, err := parseLsofName(value, v6)
			if err != nil {
				return nil, err
			}
			if ok {
				e.protocol = protocol
				out[e] = append(out[e], pid)
			}
		}
	}
	return out, nil
}

// parseLsofName reads "127.0.0.1:80", "[::1]:80" or "*:80". It returns false
// for connected and unbound sockets.
func parseLsofName(name string, v6 bool) (endpoint, bool, error) {
	i := strings.LastIndexByte(name, ':')
	if strings.Contains(name, "->") || strings.HasSuffix(name, ":*") {
		return endpoint{}, false, nil
	}
	if i < 0 {
		return endpoint{}, false, fmt.Errorf("unexpected address %q from lsof", name)
	}
	port, err := strconv.ParseUint(name[i+1:], 10, 16)
	if err != nil {
		return endpoint{}, false, fmt.Errorf("unexpected port in %q from lsof", name)
	}
	host := strings.Trim(name[:i], "[]")
	if host == "*" {
		host = "0.0.0.0"
		if v6 {
			host = "::"
		}
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return endpoint{}, false, fmt.Errorf("unexpected address in %q from lsof", name)
	}
	return endpoint{address: plain(addr), port: uint16(port)}, true, nil
}

// parseProcArgs reads kern.procargs2: the number of arguments, the path of the
// executable, padding, the arguments, and then the environment, which may hold
// secrets and is not read.
func parseProcArgs(data []byte) (executable string, args []string) {
	if len(data) < 4 {
		return "", nil
	}
	count := int(int32(binary.NativeEndian.Uint32(data)))
	path, rest, ok := bytes.Cut(data[4:], []byte{0})
	if !ok {
		return "", nil
	}
	rest = bytes.TrimLeft(rest, "\x00")
	for range max(0, count) {
		arg, after, ok := bytes.Cut(rest, []byte{0})
		if !ok {
			break
		}
		args = append(args, string(arg))
		rest = after
	}
	return string(path), args
}
