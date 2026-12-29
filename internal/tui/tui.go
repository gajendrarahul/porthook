// Package tui is the interactive terminal interface.
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/ports"
)

// Options configures the interface.
type Options struct {
	Service     ports.Service
	CommonPorts []uint16
	StopTimeout time.Duration
}

// Run shows the interface until the user quits or ctx is cancelled.
func Run(ctx context.Context, in io.Reader, out io.Writer, o Options) error {
	// Cancelling on return ends any scan or stop still in progress.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	_, err := tea.NewProgram(newModel(ctx, o), tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out)).Run()
	if errors.Is(err, tea.ErrInterrupted) || errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return nil
	}
	return err
}

type screen int

const (
	screenList screen = iota
	screenDetail
	screenConfirm
	screenStopping
)

// row is one line of the list: a socket, or a port that only Docker reports.
type row struct {
	result ports.Result // just this entry, so that Choose considers nothing else
	port   uint16
}

type (
	scanned struct {
		id     int // scans started before a newer one are ignored
		result ports.Result
		err    error
	}
	stopped struct {
		target ports.Target
		after  ports.Result
		err    error
	}
)

type model struct {
	ctx context.Context // for background commands; ends with Run
	o   Options

	screen        screen
	width, height int

	scanID   int
	scanning bool
	all      bool
	rows     []row
	cursor   int
	scanErr  error
	dockErr  error

	target  ports.Target
	mode    ports.StopMode
	message string // outcome of the last action
}

func newModel(ctx context.Context, o Options) model {
	return model{ctx: ctx, o: o, scanID: 1, scanning: true, width: 80, height: 24}
}

func (m model) Init() tea.Cmd { return m.scan() }

func (m model) scan() tea.Cmd {
	filter := ports.Filter{Ports: m.o.CommonPorts}
	if m.all {
		filter.Ports = nil
	}
	ctx, service, id := m.ctx, m.o.Service, m.scanID
	return func() tea.Msg {
		r, err := service.Scan(ctx, filter)
		return scanned{id, r, err}
	}
}

func (m model) rescan() (model, tea.Cmd) {
	m.scanID++
	m.scanning = true
	return m, m.scan()
}

func (m model) stop() tea.Cmd {
	ctx, o, target, mode := m.ctx, m.o, m.target, m.mode
	return func() tea.Msg {
		after, err := o.Service.Stop(ctx, target, mode, o.StopTimeout)
		return stopped{target, after, err}
	}
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case scanned:
		if msg.id == m.scanID {
			m = m.show(msg)
		}
	case stopped:
		m.screen = screenList
		m.message = outcome(msg)
		return m.rescan()
	case tea.KeyPressMsg:
		return m.key(msg.String())
	}
	return m, nil
}

// show replaces the list, keeping the cursor on the same port if possible.
func (m model) show(msg scanned) model {
	m.scanning = false
	m.scanErr, m.dockErr = msg.err, nil
	if msg.err != nil {
		return m
	}
	if !errors.Is(msg.result.DockerErr, ports.ErrNoDocker) {
		m.dockErr = msg.result.DockerErr
	}
	var selected uint16
	if m.cursor < len(m.rows) {
		selected = m.rows[m.cursor].port
	}
	m.rows = nil
	for _, l := range msg.result.Listeners {
		m.rows = append(m.rows, row{ports.Result{Listeners: []ports.Listener{l}}, l.Port})
	}
	for _, d := range msg.result.Detached {
		m.rows = append(m.rows, row{ports.Result{Detached: []ports.PublishedPort{d}}, d.Port})
	}
	m.cursor = min(m.cursor, max(0, len(m.rows)-1))
	for i, r := range m.rows {
		if r.port == selected {
			m.cursor = i
			break
		}
	}
	if m.screen == screenDetail {
		m.screen = screenList // the entry on display may be gone
	}
	return m
}

func (m model) key(key string) (tea.Model, tea.Cmd) {
	if key == "ctrl+c" {
		return m, tea.Quit
	}
	switch m.screen {
	case screenConfirm:
		if key == "y" {
			m.screen, m.message = screenStopping, ""
			return m, m.stop()
		}
		// Any other key is a no, so that a slip never stops anything.
		m.screen, m.message = screenList, "Cancelled. Nothing was stopped."
		return m, nil
	case screenStopping:
		return m, nil
	case screenDetail:
		if key == "esc" || key == "enter" || key == "left" {
			m.screen = screenList
			return m, nil
		}
	}

	switch key {
	case "q":
		return m, tea.Quit
	case "up", "k":
		m.cursor = max(0, m.cursor-1)
	case "down", "j":
		m.cursor = min(max(0, len(m.rows)-1), m.cursor+1)
	case "home", "g":
		m.cursor = 0
	case "end", "G":
		m.cursor = max(0, len(m.rows)-1)
	case "enter", "right":
		if len(m.rows) > 0 {
			m.screen, m.message = screenDetail, ""
		}
	case "r":
		m.message = ""
		return m.rescan()
	case "a":
		m.all, m.message = !m.all, ""
		return m.rescan()
	case "s":
		return m.ask(ports.Graceful), nil
	case "f":
		return m.ask(ports.Force), nil
	}
	return m, nil
}

// ask opens the confirmation for the selected row, or explains why it cannot.
func (m model) ask(mode ports.StopMode) model {
	if len(m.rows) == 0 {
		return m
	}
	r := m.rows[m.cursor]
	target, err := ports.Choose(r.result, r.port, ports.Selector{})
	if err == nil {
		err = m.o.Service.Check(target)
	}
	if err != nil {
		m.message = explain(err)
		return m
	}
	m.target, m.mode, m.screen, m.message = target, mode, screenConfirm, ""
	return m
}

func explain(err error) string {
	msg := "Error: " + output.Clean(err.Error())
	switch {
	case errors.Is(err, ports.ErrPermission), errors.Is(err, ports.ErrOwnerUnknown):
		msg += ". Running with sudo may help."
	case errors.Is(err, ports.ErrStillRunning):
		msg += ". Press f to end it immediately."
	case errors.Is(err, ports.ErrAmbiguous):
		msg += ". Use \"porthook ports stop\" with --pid to choose one."
	}
	return msg
}

func outcome(s stopped) string {
	if s.err != nil {
		return explain(s.err)
	}
	msg := fmt.Sprintf("Stopped %s.", output.Clean(s.target.String()))
	if len(s.after.Listeners) > 0 || len(s.after.Detached) > 0 {
		return msg + fmt.Sprintf(" Port %d is still in use; something may have restarted it.", s.target.Port)
	}
	return msg + fmt.Sprintf(" Port %d is free.", s.target.Port)
}

var (
	titleStyle    = lipgloss.NewStyle().Bold(true)
	selectedStyle = lipgloss.NewStyle().Reverse(true)
	faintStyle    = lipgloss.NewStyle().Faint(true)
	dangerStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Red)
)

func (m model) View() tea.View {
	title := "Porthook - common ports"
	if m.all {
		title = "Porthook - all ports"
	}
	if m.scanning {
		title += " (scanning...)"
	}
	header := []string{m.clip(titleStyle.Render(title)), ""}

	// The footer holds what the user must not miss, so it is never cut.
	footer := []string{""}
	if m.screen == screenConfirm {
		footer = append(footer, m.wrap(dangerStyle.Render(m.question()+" [y/N]"))...)
	}
	if m.message != "" {
		footer = append(footer, m.wrap(m.message)...)
	}
	help := "up/down move   enter details   s stop   f force stop   a all/common   r refresh   q quit"
	switch m.screen {
	case screenConfirm:
		help = "y yes   any other key no"
	case screenStopping:
		help = "ctrl+c quit"
	case screenDetail:
		help = "esc back   s stop   f force stop   q quit"
	}
	footer = append(footer, m.wrap(faintStyle.Render(help))...)

	space := max(1, m.height-len(header)-len(footer))
	var body []string
	switch m.screen {
	case screenConfirm:
		body = m.wrapAll(m.targetView())
	case screenStopping:
		body = m.wrapAll([]string{"Stopping " + output.Clean(m.target.String()) + "..."})
	case screenDetail:
		body = m.wrapAll(details(m.rows[m.cursor]))
	default:
		body = m.listView(space)
	}
	if len(body) > space {
		body = append(body[:space-1:space-1], "...")
	}

	v := tea.NewView(strings.Join(slices.Concat(header, body, footer), "\n"))
	v.AltScreen = true
	return v
}

func (m model) clip(s string) string {
	return lipgloss.NewStyle().MaxWidth(max(1, m.width)).Render(s)
}

func (m model) wrap(s string) []string {
	return strings.Split(lipgloss.Wrap(s, max(1, m.width), " "), "\n")
}

func (m model) wrapAll(lines []string) []string {
	var out []string
	for _, l := range lines {
		out = append(out, m.wrap(l)...)
	}
	return out
}

// listView fits the list into a number of lines, keeping the cursor visible.
func (m model) listView(space int) []string {
	switch {
	case m.scanErr != nil:
		return append(m.wrap("Could not read ports: "+output.Clean(m.scanErr.Error())), "Press r to try again.")
	case len(m.rows) == 0 && m.scanning:
		return []string{"Looking for ports in use..."}
	case len(m.rows) == 0 && m.all:
		return []string{"Nothing is listening."}
	case len(m.rows) == 0:
		return []string{"None of the common ports is in use. Press a to check all ports."}
	}
	lines := []string{m.clip(faintStyle.Render("  " + columns("PORT", "PROTO", "ADDRESS", "OWNER", "USER")))}
	var note []string
	if m.dockErr != nil {
		note = m.wrap("Containers could not be checked: " + output.Clean(m.dockErr.Error()))
	}
	visible := max(1, space-len(lines)-len(note))
	first := max(0, m.cursor-visible+1)
	for i := first; i < min(len(m.rows), first+visible); i++ {
		line := summary(m.rows[i])
		if i == m.cursor {
			lines = append(lines, m.clip(selectedStyle.Render("> "+line)))
		} else {
			lines = append(lines, m.clip("  "+line))
		}
	}
	return append(lines, note...)
}

func columns(port, proto, address, owner, user string) string {
	return pad(port, 6) + pad(proto, 6) + pad(address, 17) + pad(owner, 36) + user
}

// pad fills s to a display width, always leaving a space after it.
func pad(s string, width int) string {
	return s + strings.Repeat(" ", max(1, width-lipgloss.Width(s)))
}

func summary(r row) string {
	if len(r.result.Detached) > 0 {
		d := r.result.Detached[0]
		return columns(fmt.Sprint(d.Port), string(d.Protocol), d.Address.String(),
			"container "+output.Clean(d.Container.Name), "(no socket here)")
	}
	l := r.result.Listeners[0]
	owner := "(unknown)"
	switch l.Owner() {
	case ports.OwnerContainer:
		owner = "container " + output.Clean(l.Container.Name)
	case ports.OwnerProcess:
		owner = fmt.Sprintf("%s (%d)", output.Clean(l.Processes[0].Name), l.Processes[0].PID)
		if more := len(l.Processes) - 1; more > 0 {
			owner += fmt.Sprintf(" +%d", more)
		}
	}
	return columns(fmt.Sprint(l.Port), string(l.Protocol), l.Address.String(), owner, user(l.User, l.UID))
}

func user(name string, uid uint32) string {
	if name == "" {
		return fmt.Sprintf("uid %d", uid)
	}
	return output.Clean(name)
}

func field(label, value string) string { return fmt.Sprintf("  %-12s%s", label, output.Clean(value)) }

func details(r row) []string {
	lines := []string{summary(r), ""}
	if len(r.result.Detached) > 0 {
		lines = append(lines, containerLines(r.result.Detached[0].Container)...)
		return append(lines, "", "Docker publishes this port, but no socket on this machine belongs to it.")
	}
	l := r.result.Listeners[0]
	switch l.Owner() {
	case ports.OwnerContainer:
		lines = append(lines, containerLines(*l.Container)...)
	case ports.OwnerProcess:
		for _, p := range l.Processes {
			lines = append(lines, processLines(p)...)
		}
	default:
		lines = append(lines, "The owner could not be determined. Running with sudo may show it.")
	}
	return lines
}

func containerLines(c ports.Container) []string {
	lines := []string{"Container " + output.Clean(c.Name), field("Image", c.Image), field("ID", c.ID[:min(12, len(c.ID))])}
	if c.Project != "" {
		lines = append(lines, field("Project", c.Project))
	}
	return lines
}

func processLines(p ports.Process) []string {
	lines := []string{
		fmt.Sprintf("Process %d: %s", p.PID, output.Clean(p.Name)),
		field("User", user(p.User, p.UID)),
		field("Command", strings.Join(ports.MaskArgs(p.Args), " ")),
	}
	if p.Service != "" {
		lines = append(lines, field("Service", p.Service+" (systemd may start it again)"))
	}
	return lines
}

// targetView describes what is about to be stopped.
func (m model) targetView() []string {
	port := field("Port", fmt.Sprint(m.target.Port))
	var lines []string
	if m.target.Container != nil {
		lines = containerLines(*m.target.Container)
	} else {
		lines = processLines(*m.target.Process)
	}
	// The port comes second, so that a very long command cannot hide it.
	lines = slices.Insert(lines, 1, port)
	if m.target.Detached() {
		lines = append(lines, "", "No socket on this machine belongs to it, so this may not free the port here.")
	}
	return lines
}

func (m model) question() string {
	switch {
	case m.mode == ports.Force:
		return "End it immediately? Unsaved data may be lost."
	case m.target.Container != nil:
		return fmt.Sprintf("Stop this container? Docker will kill it if it has not exited after %s.", m.o.StopTimeout)
	default:
		return "Ask this process to exit?"
	}
}
