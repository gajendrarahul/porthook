package osproc

import (
	"net/netip"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/gajendrarahul/porthook/internal/ports"
)

func TestParseTable(t *testing.T) {
	data := make([]byte, 4+tcp4Row.size)
	data[0] = 1
	row := data[4:]
	copy(row[4:], []byte{127, 0, 0, 1, 0, 80})
	row[20] = 7
	got, err := tcp4Row.parse(data, ports.Filter{})
	if err != nil || len(got) != 1 || got[0] != (socket{ports.TCP, netip.MustParseAddr("127.0.0.1"), 80, 7}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := tcp4Row.parse(data[:20], ports.Filter{}); err == nil {
		t.Error("accepted a cut table")
	}
}

func isCritical(id ports.Identity) (bool, error) {
	h, err := open(id, 0)
	if err != nil {
		return false, err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	return handleIsCritical(h)
}

func TestCriticalProcessIsProtected(t *testing.T) {
	entries, err := processEntries()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		p := describe(e)
		if p.Name != "wininit.exe" || p.StartToken == 0 {
			continue
		}
		// Reads whether it is critical, and never tries to end it.
		critical, err := isCritical(p.Identity())
		if err != nil || !critical {
			t.Errorf("wininit.exe: critical %v, %v", critical, err)
		}
		return
	}
	t.Skip("wininit.exe cannot be examined here")
}
