package osproc

import (
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/gajendrarahul/porthook/internal/ports"
)

const header = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

// kernelHex encodes an address as the kernel prints it on this machine.
func kernelHex(addr string) string {
	raw := netip.MustParseAddr(addr).AsSlice()
	for word := range slices.Chunk(raw, 4) {
		binary.BigEndian.PutUint32(word, binary.NativeEndian.Uint32(word))
	}
	return strings.ToUpper(hex.EncodeToString(raw))
}

func row(addr, port, state, uid, inode string) string {
	return "   0: " + kernelHex(addr) + ":" + port + " 00000000:0000 " + state +
		" 00000000:00000000 00:00000000 00000000 " + uid + " 0 " + inode + " 1 0\n"
}

func TestParseSockets(t *testing.T) {
	table := header +
		row("127.0.0.1", "0CEA", "0A", "102", "14486") +
		row("::1", "1F90", "0A", "0", "7") +
		row("::ffff:10.0.0.1", "1F90", "0A", "0", "8") +
		row("127.0.0.1", "1F90", "01", "0", "9") // an established connection
	got, err := parseSockets(strings.NewReader(table), ports.TCP, ports.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	want := []socket{
		{ports.TCP, netip.MustParseAddr("127.0.0.1"), 3306, 102, 14486},
		{ports.TCP, netip.MustParseAddr("::1"), 8080, 0, 7},
		{ports.TCP, netip.MustParseAddr("10.0.0.1"), 8080, 0, 8},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	got, err = parseSockets(strings.NewReader(table), ports.TCP, ports.Filter{Ports: []uint16{3306}})
	if err != nil || len(got) != 1 || got[0].port != 3306 {
		t.Errorf("filtered: got %+v, %v", got, err)
	}
}

func TestParseSocketsUDPKeepsOnlyUnconnected(t *testing.T) {
	table := header + row("0.0.0.0", "0035", "07", "0", "1") + row("10.0.0.1", "0036", "01", "0", "2")
	got, err := parseSockets(strings.NewReader(table), ports.UDP, ports.Filter{})
	if err != nil || len(got) != 1 || got[0].port != 53 {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestParseSocketsRejectsUnknownFormat(t *testing.T) {
	for _, line := range []string{
		"garbage\n",
		"0: ZZ:0050 0:0 0A 0 0 0 0 0 1\n",
		"0: 0100007F:FFFFF 0:0 0A 0 0 0 0 0 1\n",
		"0: 0100007F:0050 0:0 0A 0 0 0 x 0 1\n",
		"0: 0100007F:0050 0:0 0A 0 0 0 0 0 x\n",
	} {
		if _, err := parseSockets(strings.NewReader(header+line), ports.TCP, ports.Filter{}); err == nil {
			t.Errorf("no error for %q", line)
		}
	}
}

func TestParseStat(t *testing.T) {
	tail := " S 42 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 98765 0 0"
	for _, name := range []string{"node", "a) b (c", "tmux: server"} {
		got, err := parseStat("7 (" + name + ")" + tail)
		if err != nil || got != (stat{name, "S", 42, 98765}) {
			t.Errorf("%q: got %+v, %v", name, got, err)
		}
	}
	for _, bad := range []string{"", "7 node S 1", ")(", "7 (x) S 1"} {
		if _, err := parseStat(bad); err == nil {
			t.Errorf("no error for %q", bad)
		}
	}
}

func TestParseUIDUsesEffectiveUser(t *testing.T) {
	if uid, ok := parseUID("Name:\tx\nUid:\t1000\t33\t1000\t33\nGid:\t1\t1\t1\t1\n"); !ok || uid != 33 {
		t.Errorf("got %d, %v", uid, ok)
	}
	if _, ok := parseUID("Name:\tx\n"); ok {
		t.Error("expected no user")
	}
}

func TestParseService(t *testing.T) {
	tests := []struct {
		in, name string
		user     bool
	}{
		{"0::/system.slice/mysql.service\n", "mysql.service", false},
		{"0::/system.slice/system-postgresql.slice/postgresql@18-main.service\n", "postgresql@18-main.service", false},
		{"0::/user.slice/user-1000.slice/user@1000.service/app.slice/web.service\n", "web.service", true},
		{"0::/user.slice/user-1000.slice/user@1000.service/app.slice/term.scope\n", "", false},
		{"0::/user.slice/user-1000.slice/session-2.scope\n", "", false},
		{"0::/init.scope\n", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		if name, user := parseService(tt.in); name != tt.name || user != tt.user {
			t.Errorf("parseService(%q) = %q, %v", tt.in, name, user)
		}
	}
}

func TestDisplayName(t *testing.T) {
	tests := []struct {
		comm, exe string
		args      []string
		want      string
	}{
		{"mysqld", "", nil, "mysqld"},
		{"nginx", "/usr/sbin/nginx", []string{"nginx: master process"}, "nginx"},
		{"MainThread", "/usr/bin/node", []string{"node", "server.js"}, "node"},
		{"gunicorn", "/usr/bin/python3.12", []string{"/usr/bin/python3", "/usr/bin/gunicorn"}, "gunicorn"},
		{"a-very-long-nam", "/opt/a-very-long-name-server", nil, "a-very-long-name-server"},
		{"MainThread", "/usr/bin/node (deleted)", nil, "node"},
	}
	for _, tt := range tests {
		if got := displayName(tt.comm, tt.exe, tt.args); got != tt.want {
			t.Errorf("displayName(%q, %q, %q) = %q, want %q", tt.comm, tt.exe, tt.args, got, tt.want)
		}
	}
}

func FuzzParseSockets(f *testing.F) {
	f.Add(header + row("127.0.0.1", "0CEA", "0A", "102", "14486"))
	f.Add(header + row("::1", "0CEA", "0A", "102", "14486"))
	f.Fuzz(func(t *testing.T, s string) {
		got, err := parseSockets(strings.NewReader(s), ports.TCP, ports.Filter{})
		if err != nil {
			return
		}
		for _, sock := range got {
			if !sock.address.IsValid() {
				t.Errorf("invalid address from %q", s)
			}
		}
	})
}

func FuzzParseStat(f *testing.F) {
	f.Add("7 (a) b (c) S 42 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 98765 0 0")
	f.Fuzz(func(_ *testing.T, s string) { _, _ = parseStat(s) })
}
