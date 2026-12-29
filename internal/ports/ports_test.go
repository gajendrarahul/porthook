package ports

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
)

type fakeInspector struct {
	listeners []Listener
	err       error
}

func (f fakeInspector) Listeners(context.Context, Filter) ([]Listener, error) {
	return f.listeners, f.err
}

func pids(ps []Process) []int {
	var out []int
	for _, p := range ps {
		out = append(out, p.PID)
	}
	return out
}

func TestScanMergesReusedPortsAndPutsMasterFirst(t *testing.T) {
	lo := netip.MustParseAddr("127.0.0.1")
	worker := func(pid int) Process { return Process{PID: pid, ParentPID: 50} }
	got, err := listeners(t.Context(), fakeInspector{listeners: []Listener{
		{Protocol: TCP, Address: lo, Port: 80, Reason: ReasonPermission},
		{Protocol: TCP, Address: lo, Port: 80, Processes: []Process{worker(10), {PID: 50, ParentPID: 1}}},
		{Protocol: TCP, Address: lo, Port: 80, Processes: []Process{worker(60), worker(10)}},
	}}, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d listeners, want 1", len(got))
	}
	if want := []int{50, 10, 60}; !slices.Equal(pids(got[0].Processes), want) {
		t.Errorf("PIDs = %v, want %v", pids(got[0].Processes), want)
	}
	if got[0].Reason != "" {
		t.Errorf("Reason = %q for a known owner", got[0].Reason)
	}
}

func TestScanKeepsDistinctEndpointsInOrder(t *testing.T) {
	lo, any4 := netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("0.0.0.0")
	in := fakeInspector{listeners: []Listener{
		{Protocol: TCP, Address: lo, Port: 90},
		{Protocol: UDP, Address: lo, Port: 80},
		{Protocol: TCP, Address: lo, Port: 80, UID: 2},
		{Protocol: TCP, Address: lo, Port: 80, UID: 1},
		{Protocol: TCP, Address: any4, Port: 80},
	}}
	got, err := listeners(t.Context(), in, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	want := []int{4, 3, 2, 1, 0}
	for i, w := range want {
		if g, w := got[i], in.listeners[w]; g.Port != w.Port || g.Protocol != w.Protocol || g.Address != w.Address || g.UID != w.UID {
			t.Errorf("position %d = %+v, want %+v", i, g, w)
		}
	}
}

func TestScanReturnsInspectorError(t *testing.T) {
	if _, err := listeners(t.Context(), fakeInspector{err: ErrUnsupported}, Filter{}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("got %v", err)
	}
}

func TestFilterMatch(t *testing.T) {
	f := Filter{Ports: []uint16{80}, Protocols: []Protocol{TCP}}
	if !f.Match(TCP, 80) || f.Match(UDP, 80) || f.Match(TCP, 81) || !(Filter{}).Match(UDP, 9) {
		t.Error("unexpected filter result")
	}
}

func TestMaskArgs(t *testing.T) {
	tests := []struct{ in, want []string }{
		{[]string{"node", "server.js", "--port=80"}, []string{"node", "server.js", "--port=80"}},
		{[]string{"x", "--password=a b"}, []string{"x", "--password=***"}},
		{[]string{"x", "--api-key", "abc", "run"}, []string{"x", "--api-key", "***", "run"}},
		{[]string{"x", "--token", "--verbose", "y"}, []string{"x", "--token", "--verbose", "y"}},
		{[]string{"env", "DB_PASSWORD=abc"}, []string{"env", "DB_PASSWORD=***"}},
		{[]string{"x", "postgres://me:pw@db/app"}, []string{"x", "postgres://me:***@db/app"}},
		{[]string{"worker: secret=abc queue=q"}, []string{"worker: secret=*** queue=q"}},
		{[]string{"java -Dclient.secret=abc -jar a"}, []string{"java -Dclient.secret=*** -jar a"}},
	}
	for _, tt := range tests {
		original := slices.Clone(tt.in)
		if got := MaskArgs(tt.in); !slices.Equal(got, tt.want) {
			t.Errorf("MaskArgs(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if !slices.Equal(tt.in, original) {
			t.Errorf("MaskArgs modified its input %q", original)
		}
	}
}
