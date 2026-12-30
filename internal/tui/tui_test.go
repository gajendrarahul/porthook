package tui

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/gajendrarahul/porthook/internal/ports"
)

type system struct {
	listeners []ports.Listener
	err       error
	signals   []ports.StopMode
	stubborn  bool
}

func (s *system) Listeners(_ context.Context, f ports.Filter) ([]ports.Listener, error) {
	return slices.DeleteFunc(slices.Clone(s.listeners), func(l ports.Listener) bool { return !f.Match(l.Protocol, l.Port) }), s.err
}
func (*system) Ancestors() ([]int, error) { return []int{99}, nil }
func (s *system) Signal(id ports.Identity, mode ports.StopMode) error {
	s.signals = append(s.signals, mode)
	if s.stubborn && mode == ports.Graceful {
		return nil
	}
	s.stubborn = false
	s.listeners = slices.DeleteFunc(s.listeners, func(l ports.Listener) bool {
		return len(l.Processes) > 0 && l.Processes[0].PID == id.PID
	})
	return nil
}
func (s *system) WaitExit(ctx context.Context, _ ports.Identity) error {
	if s.stubborn {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func listen(port uint16, pid int, name string) ports.Listener {
	l := ports.Listener{Protocol: ports.TCP, Address: netip.MustParseAddr("127.0.0.1"), Port: port, User: "me"}
	if pid == 0 {
		l.Reason = ports.ReasonPermission
	} else {
		l.Processes = []ports.Process{{PID: pid, Name: name, User: "me", Args: []string{name, "--password=hunter2"}}}
	}
	return l
}

// ui drives a model as Bubble Tea would, running each command to completion.
type ui struct {
	t *testing.T
	m tea.Model
}

func start(t *testing.T, s *system) *ui {
	m := newModel(t.Context(), Options{
		Service: ports.Service{System: s}, CommonPorts: []uint16{80, 81, 82, 83}, StopTimeout: 10 * time.Millisecond,
	})
	u := &ui{t, m}
	u.run(m.Init())
	return u
}

func (u *ui) run(cmd tea.Cmd) {
	for cmd != nil {
		msg := cmd()
		if _, quit := msg.(tea.QuitMsg); quit {
			return
		}
		u.m, cmd = u.m.Update(msg)
	}
}

func (u *ui) press(keys ...string) {
	for _, k := range keys {
		var cmd tea.Cmd
		u.m, cmd = u.m.Update(keyPress(k))
		u.run(cmd)
	}
}

func keyPress(k string) tea.KeyPressMsg {
	switch k {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	}
	return tea.KeyPressMsg{Code: rune(k[0]), Text: k}
}

func (u *ui) see(want ...string) {
	u.t.Helper()
	view := u.m.View().Content
	for _, w := range want {
		if !strings.Contains(view, w) {
			u.t.Errorf("screen does not show %q:\n%s", w, view)
		}
	}
}

func TestStates(t *testing.T) {
	loading := newModel(t.Context(), Options{})
	if v := loading.View().Content; !strings.Contains(v, "Looking for ports") {
		t.Errorf("loading: %s", v)
	}
	u := start(t, &system{})
	u.see("None of the common ports")
	u.press("a")
	u.see("all ports", "Nothing is listening")
	start(t, &system{err: errors.New("boom")}).see("Could not read ports: boom", "try again")
}

func TestStopNeedsConfirmation(t *testing.T) {
	s := &system{listeners: []ports.Listener{listen(80, 1000, "one"), listen(81, 1001, "two")}}
	u := start(t, s)
	u.press("down", "s")
	u.see("Process 1001: two", "--password=***", "Ask this process to exit?")
	for _, no := range []string{"n", "enter", "esc", "s", "q"} {
		u.press(no)
		u.see("Nothing was stopped", "one (1000)")
		u.press("s")
	}
	if len(s.signals) != 0 {
		t.Fatalf("signalled without confirmation: %v", s.signals)
	}
	u.press("y")
	u.see("Stopped process 1001 (two). Port 81 is free.", "one (1000)")
	if !slices.Equal(s.signals, []ports.StopMode{ports.Graceful}) {
		t.Errorf("signals = %v", s.signals)
	}
}

func TestStubbornProcess(t *testing.T) {
	s := &system{listeners: []ports.Listener{listen(80, 1000, "one")}, stubborn: true}
	u := start(t, s)
	u.press("s", "y")
	u.see("still running", "Press f")
	u.press("f")
	u.see("End it immediately?")
	u.press("y")
	u.see("Port 80 is free")
	if !slices.Equal(s.signals, []ports.StopMode{ports.Graceful, ports.Force}) {
		t.Errorf("signals = %v", s.signals)
	}
}

func TestCannotStop(t *testing.T) {
	u := start(t, &system{listeners: []ports.Listener{listen(80, 0, "")}})
	u.press("s")
	u.see("owner is unknown", ports.ElevatedHow)
	u = start(t, &system{listeners: []ports.Listener{listen(80, 99, "shell")}})
	u.press("s")
	u.see("refusing to stop")
}

func TestDetailHidesSecretsAndEscapes(t *testing.T) {
	u := start(t, &system{listeners: []ports.Listener{listen(80, 1000, "a\x1b]0;x\x07b")}})
	check := func() {
		t.Helper()
		if v := u.m.View().Content; strings.Contains(v, "hunter2") || strings.Contains(v, "\x1b]") || strings.Contains(v, "\x07") {
			t.Errorf("unsafe screen: %q", v)
		}
	}
	check()
	u.press("enter")
	u.see("Process 1000", "esc back")
	check()
	u.press("esc")
	u.see("enter details")
}

func TestScrollingKeepsSelectionVisible(t *testing.T) {
	var ls []ports.Listener
	for i := range 50 {
		ls = append(ls, listen(uint16(1000+i), 2000+i, "p"))
	}
	u := start(t, &system{listeners: ls})
	u.press("a")
	u.m, _ = u.m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	for range 60 {
		u.press("down")
	}
	u.see("> 1049")
	view := u.m.View().Content
	if n := strings.Count(view, "\n") + 1; n > 12 {
		t.Errorf("%d lines do not fit in 12", n)
	}
	u.press("g")
	u.see("> 1000")
}

func TestLongCommandNeverHidesTheQuestion(t *testing.T) {
	l := listen(80, 1000, "one")
	l.Processes[0].Args = []string{strings.Repeat("very-long-argument ", 200)}
	u := start(t, &system{listeners: []ports.Listener{l}})
	u.m, _ = u.m.Update(tea.WindowSizeMsg{Width: 40, Height: 14})
	u.press("s")
	u.see("Process 1000: one", "Port", "[y/N]", "y yes")
	if n := strings.Count(u.m.View().Content, "\n") + 1; n > 14 {
		t.Errorf("%d lines do not fit in 14", n)
	}
	u.m, _ = u.m.Update(tea.WindowSizeMsg{Width: 1, Height: 1}) // must not panic
	_ = u.m.View()
}

func TestOldScanIsIgnored(t *testing.T) {
	u := start(t, &system{listeners: []ports.Listener{listen(80, 1000, "one")}})
	u.m, _ = u.m.Update(scanned{id: 0, err: errors.New("stale")})
	u.see("one (1000)")
}
