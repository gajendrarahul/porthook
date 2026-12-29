package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/gajendrarahul/porthook/internal/config"
	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/ports"
)

const hiddenOwnerHint = "Some owners are hidden because their processes belong to other users. Running with sudo may show them."

type scanFlags struct {
	ports    []int
	all      bool
	protocol string
}

func (a *app) portsCommand() *cobra.Command {
	cmd := a.scanCommand("ports", "See what is using local ports")
	cmd.Long = "See what is using local ports. With no subcommand, this is the same as \"ports scan\"."
	cmd.AddCommand(
		a.scanCommand("scan", "List what is using the common ports, or the ones you choose"),
		a.inspectCommand(),
	)
	return cmd
}

func (a *app) scanCommand(use, short string) *cobra.Command {
	var f scanFlags
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  noArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return a.runScan(cmd, f) },
	}
	cmd.Flags().IntSliceVarP(&f.ports, "port", "p", nil, "port to check; repeat for more (default: ports.common setting)")
	cmd.Flags().BoolVar(&f.all, "all", false, "check every port")
	addProtocolFlag(cmd, &f.protocol)
	return cmd
}

func (a *app) inspectCommand() *cobra.Command {
	var protocol string
	cmd := &cobra.Command{
		Use:   "inspect <port>",
		Short: "Show everything known about one port",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return usageError{errors.New("inspect needs exactly one port, for example: porthook ports inspect 3306")}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error { return a.runInspect(cmd, args[0], protocol) },
	}
	addProtocolFlag(cmd, &protocol)
	return cmd
}

func addProtocolFlag(cmd *cobra.Command, p *string) {
	cmd.Flags().StringVar(p, "protocol", "all", "tcp, udp or all")
}

func parseProtocol(s string) ([]ports.Protocol, error) {
	switch s {
	case "all":
		return []ports.Protocol{ports.TCP, ports.UDP}, nil
	case string(ports.TCP), string(ports.UDP):
		return []ports.Protocol{ports.Protocol(s)}, nil
	}
	return nil, usageError{fmt.Errorf("unknown protocol %q (use tcp, udp or all)", s)}
}

func (a *app) runScan(cmd *cobra.Command, f scanFlags) error {
	protocols, err := parseProtocol(f.protocol)
	if err != nil {
		return err
	}
	chosen := cmd.Flags().Changed("port")
	if chosen && f.all {
		return usageError{errors.New("use either --port or --all, not both")}
	}
	cfg, log, err := a.load(cmd)
	if err != nil {
		return err
	}
	filter := ports.Filter{Protocols: protocols}
	switch {
	case chosen:
		if filter.Ports, err = config.ParsePorts(f.ports); err != nil {
			return usageError{err}
		}
		if len(filter.Ports) == 0 {
			return usageError{errors.New("--port needs a port number")}
		}
	case !f.all:
		filter.Ports = cfg.CommonPorts.Ports
	}

	start := time.Now()
	found, err := ports.Scan(cmd.Context(), a.env.Ports, filter)
	if err != nil {
		return err
	}
	log.Debug("ports scanned", "found", len(found), "duration", time.Since(start))
	warnings := scanWarnings(found)
	if a.json {
		return output.JSON(a.env.Stdout, "ports.scan", scanResult{
			Scope:     scope{All: f.all, Ports: emptyIfNil(filter.Ports), Protocols: protocols},
			Listeners: listenersJSON(found, false),
		}, warnings...)
	}
	if _, err := fmt.Fprint(a.env.Stdout, scanText(found, filter.Ports)); err != nil {
		return err
	}
	return a.printWarnings(warnings)
}

func (a *app) runInspect(cmd *cobra.Command, arg, protocol string) error {
	protocols, err := parseProtocol(protocol)
	if err != nil {
		return err
	}
	port, err := strconv.ParseUint(arg, 10, 16)
	if err != nil || port == 0 {
		return usageError{fmt.Errorf("%q is not a port number (1-65535)", arg)}
	}
	if _, _, err := a.load(cmd); err != nil {
		return err
	}
	found, err := ports.Scan(cmd.Context(), a.env.Ports, ports.Filter{Ports: []uint16{uint16(port)}, Protocols: protocols})
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return notFoundError{fmt.Sprintf("nothing is listening on port %d", port)}
	}
	warnings := scanWarnings(found)
	if a.json {
		return output.JSON(a.env.Stdout, "ports.inspect", inspectResult{
			Port: uint16(port), Listeners: listenersJSON(found, true),
		}, warnings...)
	}
	if _, err := fmt.Fprint(a.env.Stdout, inspectText(found)); err != nil {
		return err
	}
	return a.printWarnings(warnings)
}

func scanWarnings(found []ports.Listener) []string {
	hidden := func(l ports.Listener) bool { return l.Reason == ports.ReasonPermission }
	if slices.ContainsFunc(found, hidden) {
		return []string{hiddenOwnerHint}
	}
	return nil
}

func (a *app) printWarnings(warnings []string) error {
	for _, w := range warnings {
		if _, err := fmt.Fprintf(a.env.Stderr, "\nNote: %s\n", w); err != nil {
			return err
		}
	}
	return nil
}

func scanText(found []ports.Listener, requested []uint16) string {
	var b strings.Builder
	if len(found) > 0 {
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "PORT\tPROTO\tADDRESS\tPID\tPROCESS\tUSER")
		for _, l := range found {
			pid, name := "-", "(unknown)"
			if len(l.Processes) > 0 {
				pid, name = strconv.Itoa(l.Processes[0].PID), output.Clean(l.Processes[0].Name)
			}
			if more := len(l.Processes) - 1; more > 0 {
				name += fmt.Sprintf(" (+%d more)", more)
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", l.Port, l.Protocol, l.Address, pid, name, userText(l.User, l.UID))
		}
		_ = tw.Flush() // a strings.Builder cannot fail
	}

	var unused []string
	for _, p := range requested {
		if !slices.ContainsFunc(found, func(l ports.Listener) bool { return l.Port == p }) {
			unused = append(unused, strconv.Itoa(int(p)))
		}
	}
	switch {
	case len(unused) > 0:
		if len(found) > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "Nothing listening on: %s\n", strings.Join(unused, ", "))
	case len(found) == 0:
		b.WriteString("No listening ports found.\n")
	}
	return b.String()
}

func inspectText(found []ports.Listener) string {
	var b strings.Builder
	for i, l := range found {
		if i > 0 {
			b.WriteByte('\n')
		}
		state := "listening"
		if l.Protocol == ports.UDP {
			state = "bound"
		}
		fmt.Fprintf(&b, "Port %d/%s on %s (%s)\n", l.Port, l.Protocol, l.Address, state)
		if len(l.Processes) == 0 {
			fmt.Fprintf(&b, "  Owner unknown: %s\n  Socket user: %s\n", reasonText(l.Reason), userText(l.User, l.UID))
		}
		for _, p := range l.Processes {
			fmt.Fprintf(&b, "  Process %d: %s\n", p.PID, output.Clean(p.Name))
			line := func(label, value string) {
				if value != "" {
					fmt.Fprintf(&b, "    %-12s%s\n", label, output.Clean(value))
				}
			}
			line("User", userText(p.User, p.UID))
			line("Executable", p.Executable)
			line("Command", strings.Join(ports.MaskArgs(p.Args), " "))
			line("Parent", strconv.Itoa(p.ParentPID))
			if !p.StartedAt.IsZero() {
				line("Started", p.StartedAt.Local().Format("2006-01-02 15:04:05"))
			}
		}
	}
	return b.String()
}

func reasonText(r ports.Reason) string {
	if r == ports.ReasonPermission {
		return "its process could not be examined, probably because it belongs to another user"
	}
	return "no visible process holds this socket; it may belong to the kernel, a container or another namespace"
}

func userText(name string, uid uint32) string {
	if name == "" {
		return fmt.Sprintf("uid %d", uid)
	}
	return output.Clean(name)
}

// The types below are the documented JSON format.

type scanResult struct {
	Scope     scope          `json:"scope"`
	Listeners []listenerJSON `json:"listeners"`
}

type scope struct {
	All       bool             `json:"all"`
	Ports     []uint16         `json:"ports"`
	Protocols []ports.Protocol `json:"protocols"`
}

type inspectResult struct {
	Port      uint16         `json:"port"`
	Listeners []listenerJSON `json:"listeners"`
}

type listenerJSON struct {
	Protocol  ports.Protocol `json:"protocol"`
	Address   string         `json:"address"`
	Port      uint16         `json:"port"`
	OwnerKind string         `json:"owner_kind"`
	UID       uint32         `json:"uid"`
	User      string         `json:"user"`
	Processes []processJSON  `json:"processes"`
	Reason    ports.Reason   `json:"reason"`
}

type processJSON struct {
	PID        int      `json:"pid"`
	ParentPID  int      `json:"parent_pid"`
	Name       string   `json:"name"`
	Executable string   `json:"executable"`
	UID        uint32   `json:"uid"`
	User       string   `json:"user"`
	StartedAt  string   `json:"started_at"`
	Command    []string `json:"command,omitempty"`
}

func listenersJSON(found []ports.Listener, withCommand bool) []listenerJSON {
	out := make([]listenerJSON, 0, len(found))
	for _, l := range found {
		j := listenerJSON{
			Protocol: l.Protocol, Address: l.Address.String(), Port: l.Port, OwnerKind: "unknown",
			UID: l.UID, User: l.User, Processes: []processJSON{}, Reason: l.Reason,
		}
		for _, p := range l.Processes {
			j.OwnerKind = "process"
			pj := processJSON{
				PID: p.PID, ParentPID: p.ParentPID, Name: p.Name, Executable: p.Executable, UID: p.UID, User: p.User,
			}
			if !p.StartedAt.IsZero() {
				pj.StartedAt = p.StartedAt.UTC().Format(time.RFC3339)
			}
			if withCommand {
				pj.Command = ports.MaskArgs(p.Args)
			}
			j.Processes = append(j.Processes, pj)
		}
		out = append(out, j)
	}
	return out
}

func emptyIfNil(p []uint16) []uint16 {
	if p == nil {
		return []uint16{}
	}
	return p
}
