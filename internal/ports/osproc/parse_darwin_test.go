package osproc

import (
	"encoding/binary"
	"net/netip"
	"reflect"
	"slices"
	"testing"

	"github.com/gajendrarahul/porthook/internal/ports"
)

// table builds a socket table with one socket for each argument.
func table(sockets ...func(pcb, sock []byte)) []byte {
	record := func(size int, kind uint32) []byte {
		b := make([]byte, (size+7)&^7)
		binary.NativeEndian.PutUint32(b, uint32(size))
		binary.NativeEndian.PutUint32(b[4:], kind)
		return b
	}
	out := record(tableHeaderSize, 0)
	for _, f := range sockets {
		pcb, sock := record(pcbMinSize+20, kindPCB), record(socketMinSize+36, kindSocket)
		f(pcb, sock)
		out = slices.Concat(out, pcb, sock, record(32, 0x2))
	}
	return append(out, record(tableHeaderSize, 0)...)
}

func sock(addr string, local, foreign uint16, options, uid uint32) func(pcb, sock []byte) {
	return func(pcb, sock []byte) {
		a := netip.MustParseAddr(addr)
		raw := a.As16()
		if a.Is4() {
			raw = [16]byte{12: raw[12], 13: raw[13], 14: raw[14], 15: raw[15]}
		} else {
			pcb[pcbVersion] = versionIPv6
		}
		copy(pcb[pcbLocalAddr:], raw[:])
		binary.BigEndian.PutUint16(pcb[pcbLocalPort:], local)
		binary.BigEndian.PutUint16(pcb[pcbForeignPort:], foreign)
		binary.NativeEndian.PutUint32(sock[socketOptions:], options)
		binary.NativeEndian.PutUint32(sock[socketUID:], uid)
	}
}

func at(p ports.Protocol, addr string, port uint16) endpoint {
	return endpoint{p, netip.MustParseAddr(addr), port}
}

func TestParseSockets(t *testing.T) {
	data := table(
		sock("127.0.0.1", 80, 0, listening, 501), sock("127.0.0.1", 81, 9, 0, 501), sock("::", 82, 0, listening|4, 0),
		sock("fe80:4::1", 83, 0, listening, 1),
	)
	got, err := parseSockets(data, ports.TCP, ports.Filter{})
	want := []socket{{at(ports.TCP, "127.0.0.1", 80), 501}, {at(ports.TCP, "::", 82), 0}, {at(ports.TCP, "fe80::1", 83), 1}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("tcp: got %+v, %v", got, err)
	}
	data = table(sock("0.0.0.0", 53, 0, 0, 1), sock("0.0.0.0", 54, 9, 0, 1), sock("0.0.0.0", 0, 0, 0, 1))
	if got, err := parseSockets(data, ports.UDP, ports.Filter{}); err != nil || !slices.Equal(got, []socket{{at(ports.UDP, "0.0.0.0", 53), 1}}) {
		t.Errorf("udp: got %+v, %v", got, err)
	}
	if got, _ := parseSockets(data, ports.UDP, ports.Filter{Ports: []uint16{1}}); len(got) != 0 {
		t.Errorf("filter ignored: %+v", got)
	}
}

func TestParseLsof(t *testing.T) {
	got, err := parseLsof("p10\nf3\ntIPv4\nPTCP\nn127.0.0.1:80\nf4\ntIPv6\nPTCP\nn*:81\np11\nf3\ntIPv4\nPTCP\nn127.0.0.1:80\n" +
		"f5\ntIPv4\nPUDP\nn*:*\nf6\ntIPv4\nPUDP\nn10.0.0.1:5->10.0.0.2:6\nf7\ntIPv6\nPUDP\nn[fe80:4::1]:7\n")
	want := map[endpoint][]int{
		at(ports.TCP, "127.0.0.1", 80): {10, 11}, at(ports.TCP, "::", 81): {10}, at(ports.UDP, "fe80::1", 7): {11},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	for _, bad := range []string{"px\n", "p1\nf1\nnfoo\n", "p1\nf1\nnfoo:80\n", "p1\nf1\nn1.2.3.4:http\n"} {
		if _, err := parseLsof(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestParseProcArgsStopsBeforeEnvironment(t *testing.T) {
	data := append(binary.NativeEndian.AppendUint32(nil, 2), "/bin/x\x00\x00\x00x\x00--flag\x00SECRET=1\x00"...)
	if exe, args := parseProcArgs(data); exe != "/bin/x" || !slices.Equal(args, []string{"x", "--flag"}) {
		t.Errorf("got %q, %q", exe, args)
	}
}

func FuzzParseSockets(f *testing.F) {
	f.Add(table(sock("::1", 80, 0, listening, 1)))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseSockets(data, ports.TCP, ports.Filter{})
		_, _ = parseProcArgs(data)
		_, _ = parseLsof(string(data))
	})
}
