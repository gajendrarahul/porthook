package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/ports"
)

type stopFlags struct {
	pid       int
	container string
	protocol  string
	timeout   time.Duration
	force     bool
	yes       bool
}

func (a *app) stopCommand() *cobra.Command {
	var f stopFlags
	cmd := &cobra.Command{
		Use:   "stop <port>",
		Short: "Stop the process or container using a port",
		Long: "Stop the process or container using a port, after showing what it is and asking.\n\n" +
			"Processes are asked to exit (SIGTERM) and are never killed unless you add --force.\n" +
			"Containers are stopped by Docker, which kills them if they have not exited within the timeout.",
		Args: portArg("stop"),
		RunE: func(cmd *cobra.Command, args []string) error { return a.runStop(cmd, args[0], f) },
	}
	cmd.Flags().IntVar(&f.pid, "pid", 0, "stop this process, if several use the port")
	cmd.Flags().StringVar(&f.container, "container", "", "stop this container (name or ID), if there is more than one owner")
	cmd.Flags().DurationVar(&f.timeout, "timeout", 0, "how long to wait for it to exit (default: ports.stop_timeout setting)")
	cmd.Flags().BoolVar(&f.force, "force", false, "end it immediately, without letting it clean up")
	cmd.Flags().BoolVarP(&f.yes, "yes", "y", false, "do not ask for confirmation")
	addProtocolFlag(cmd, &f.protocol)
	return cmd
}

func (a *app) runStop(cmd *cobra.Command, arg string, f stopFlags) error {
	port, err := parsePort(arg)
	if err != nil {
		return err
	}
	protocols, err := parseProtocol(f.protocol)
	if err != nil {
		return err
	}
	changed := cmd.Flags().Changed
	switch {
	case changed("pid") && changed("container"):
		return usageError{errors.New("use either --pid or --container, not both")}
	case changed("pid") && f.pid <= 0:
		return usageError{errors.New("--pid needs a positive number")}
	case changed("container") && f.container == "":
		return usageError{errors.New("--container needs a name or ID")}
	case changed("timeout") && f.timeout <= 0:
		return usageError{errors.New("--timeout must be positive")}
	}
	cfg, log, err := a.load(cmd)
	if err != nil {
		return err
	}
	if !changed("timeout") {
		f.timeout = cfg.StopTimeout.Value
	}

	ctx := cmd.Context()
	svc := a.service(cfg)
	found, err := svc.Scan(ctx, ports.Filter{Ports: []uint16{port}, Protocols: protocols})
	if err != nil {
		return err
	}
	target, err := ports.Choose(found, port, ports.Selector{PID: f.pid, Container: f.container})
	if err != nil {
		// Docker may be the reason that the owner is not known.
		if found.DockerErr != nil && !errors.Is(found.DockerErr, ports.ErrNoDocker) {
			return fmt.Errorf("%w (containers could not be checked: %w)", withHint(err), found.DockerErr)
		}
		return withHint(err)
	}
	mode := ports.Graceful
	if f.force {
		mode = ports.Force
	}
	if err := svc.Check(target, mode); err != nil {
		return withHint(err)
	}
	if !f.yes {
		if a.json || !a.env.Interactive {
			return errNeedsConfirmation
		}
		if err := a.confirm(ctx, stopQuestion(target, mode, f.timeout)); err != nil {
			return err
		}
	}

	after, err := svc.Stop(ctx, target, mode, f.timeout)
	if err != nil {
		return withHint(err)
	}
	log.Debug("stopped", "port", port, "force", f.force)
	return a.reportStop(target, mode, after)
}

// withHint adds the next step to errors that have an obvious one.
func withHint(err error) error {
	hint := ""
	switch {
	case errors.Is(err, ports.ErrAmbiguous):
		hint = "choose one with --pid, --container or --protocol"
	case errors.Is(err, ports.ErrPermission), errors.Is(err, ports.ErrOwnerUnknown):
		hint = "running " + ports.ElevatedHow + " may help"
	case errors.Is(err, ports.ErrForceOnly):
		hint = "add --force to do that"
	case errors.Is(err, ports.ErrStillRunning):
		hint = "wait, or end it immediately with --force"
	default:
		return err
	}
	return fmt.Errorf("%w; %s", err, hint)
}

func stopQuestion(t ports.Target, mode ports.StopMode, timeout time.Duration) string {
	var b strings.Builder
	b.WriteString(targetText(t))
	b.WriteByte('\n')
	switch {
	case mode == ports.Force:
		b.WriteString("End it immediately? Unsaved data may be lost.")
	case t.Container != nil:
		fmt.Fprintf(&b, "Stop this container? Docker will kill it if it has not exited after %s.", timeout)
	default:
		b.WriteString("Ask this process to exit?")
	}
	b.WriteString(" [y/N] ")
	return b.String()
}

// targetText describes what would be stopped.
func targetText(t ports.Target) string {
	var b strings.Builder
	line := func(label, value string) {
		if value != "" {
			fmt.Fprintf(&b, "  %-12s%s\n", label, output.Clean(value))
		}
	}
	if c := t.Container; c != nil {
		fmt.Fprintf(&b, "Container %s\n", output.Clean(c.Name))
		line("Image", c.Image)
		line("ID", c.ID[:min(12, len(c.ID))])
		line("Project", c.Project)
	} else {
		p := t.Process
		fmt.Fprintf(&b, "Process %d: %s\n", p.PID, output.Clean(p.Name))
		line("User", userText(p.User, p.UID))
		line("Command", strings.Join(ports.MaskArgs(p.Args), " "))
		line("Service", p.Service)
		if p.Service != "" {
			line("Note", "systemd may start it again; use \""+systemctl(*p)+"\" instead")
		}
	}
	for _, l := range t.Listeners {
		line("Port", fmt.Sprintf("%d/%s on %s", l.Port, l.Protocol, l.Address))
	}
	if t.Detached() {
		line("Port", fmt.Sprint(t.Port))
		line("Note", "Docker publishes this port, but no socket on this machine belongs to it. Stopping the container may not free the port here.")
	}
	return b.String()
}

func systemctl(p ports.Process) string {
	if p.UserUnit {
		return "systemctl --user stop " + p.Service
	}
	return "sudo systemctl stop " + p.Service
}

// confirm asks a yes/no question. Anything but yes means no.
func (a *app) confirm(ctx context.Context, question string) error {
	if _, err := fmt.Fprint(a.env.Stderr, question); err != nil {
		return err
	}
	// Reading a terminal cannot be interrupted, so do it in the background.
	// If the user presses Ctrl+C, the process exits with the read pending.
	type reply struct {
		text string
		err  error
	}
	answer := make(chan reply, 1)
	go func() {
		text, err := bufio.NewReader(a.env.Stdin).ReadString('\n')
		answer <- reply{text, err}
	}()
	select {
	case <-ctx.Done():
		return errNotConfirmed
	case r := <-answer:
		if r.err != nil && !errors.Is(r.err, io.EOF) {
			return fmt.Errorf("read answer: %w", r.err)
		}
		switch strings.ToLower(strings.TrimSpace(r.text)) {
		case "y", "yes":
			return nil
		}
		return errNotConfirmed
	}
}

type stopResult struct {
	Port      uint16          `json:"port"`
	Process   *processJSON    `json:"process"`
	Container *containerJSON  `json:"container"`
	Forced    bool            `json:"forced"`
	PortFree  bool            `json:"port_free"`
	Remaining []listenerJSON  `json:"remaining"`
	Published []publishedJSON `json:"published_without_listener"`
}

func (a *app) reportStop(t ports.Target, mode ports.StopMode, after ports.Result) error {
	free := len(after.Listeners) == 0 && len(after.Detached) == 0
	var warnings []string
	if !free {
		warnings = append(warnings, stillInUse(t, after))
	}
	if a.json {
		res := stopResult{
			Port: t.Port, Forced: mode == ports.Force, PortFree: free,
			Remaining: listenersJSON(after.Listeners, false), Published: publishedToJSON(after.Detached),
		}
		if t.Process != nil {
			p := toProcessJSON(*t.Process, true)
			res.Process = &p
		} else {
			res.Container = toContainerJSON(t.Container)
		}
		return output.JSON(a.env.Stdout, "ports.stop", res, warnings...)
	}
	text := fmt.Sprintf("Stopped %s.", output.Clean(t.String()))
	if free {
		text += fmt.Sprintf(" Port %d is free.", t.Port)
	}
	if _, err := fmt.Fprintln(a.env.Stdout, text); err != nil {
		return err
	}
	return a.printWarnings(warnings)
}

// stillInUse explains what is using the port after a successful stop.
func stillInUse(t ports.Target, after ports.Result) string {
	msg := fmt.Sprintf("Port %d is still in use.", t.Port)
	if p := t.Process; p != nil && p.Service != "" {
		return msg + fmt.Sprintf(" %s may have been restarted; try: %s", output.Clean(p.Service), output.Clean(systemctl(*p)))
	}
	i := slices.IndexFunc(after.Listeners, func(l ports.Listener) bool { return l.Port == t.Port })
	if i >= 0 {
		_, owner := ownerText(after.Listeners[i])
		return msg + fmt.Sprintf(" Current owner: %s, user %s.", owner, userText(after.Listeners[i].User, after.Listeners[i].UID))
	}
	return msg
}
