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

func hiddenOwnerHint() string {
	return "Some owners are hidden because their processes belong to other users. Running " + ports.ElevatedHow + " may show them."
}

type scanFlags struct {
	ports    []int
	all      bool
	protocol string
	noDocker bool
}

// service returns the ports service with the configured features.
func (a *app) service(cfg config.Config) ports.Service {
	s := ports.Service{System: a.env.System}
	if cfg.Docker.Value {
		s.Containers = a.env.Containers
	}
	return s
}

func parsePort(s string) (uint16, error) {
	port, err := strconv.ParseUint(s, 10, 16)
	if err != nil || port == 0 {
		return 0, usageError{fmt.Errorf("%q is not a port number (1-65535)", s)}
	}
	return uint16(port), nil
}

func portArg(name string) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != 1 {
			return usageError{fmt.Errorf("%s needs exactly one port, for example: porthook ports %s 3306", name, name)}
		}
		return nil
	}
}

func (a *app) portsCommand() *cobra.Command {
	cmd := a.scanCommand("ports", "See what is using local ports")
	cmd.Long = "See what is using local ports. With no subcommand, this is the same as \"ports scan\"."
	cmd.AddCommand(
		a.scanCommand("scan", "List what is using the common ports, or the ones you choose"),
		a.inspectCommand(),
		a.stopCommand(),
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
	cmd.Flags().BoolVar(&f.noDocker, "no-docker", false, "do not look for containers")
	addProtocolFlag(cmd, &f.protocol)
	return cmd
}

func (a *app) inspectCommand() *cobra.Command {
	var protocol string
	cmd := &cobra.Command{
		Use:   "inspect <port>",
		Short: "Show everything known about one port",
		Args:  portArg("inspect"),
		RunE:  func(cmd *cobra.Command, args []string) error { return a.runInspect(cmd, args[0], protocol) },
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
	svc := a.service(cfg)
	if f.noDocker {
		svc.Containers = nil
	}
	found, err := svc.Scan(cmd.Context(), filter)
	if err != nil {
		return err
	}
	log.Debug("ports scanned", "listeners", len(found.Listeners), "docker_error", found.DockerErr, "duration", time.Since(start))
	warnings := scanWarnings(found)
	if a.json {
		return output.JSON(a.env.Stdout, "ports.scan", scanResult{
			Scope:     scope{All: f.all, Ports: emptyIfNil(filter.Ports), Protocols: protocols},
			Listeners: listenersJSON(found.Listeners, false),
			Published: publishedToJSON(found.Detached),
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
	port, err := parsePort(arg)
	if err != nil {
		return err
	}
	cfg, _, err := a.load(cmd)
	if err != nil {
		return err
	}
	found, err := a.service(cfg).Scan(cmd.Context(), ports.Filter{Ports: []uint16{port}, Protocols: protocols})
	if err != nil {
		return err
	}
	if len(found.Listeners) == 0 && len(found.Detached) == 0 {
		return notFoundError{fmt.Sprintf("nothing is listening on port %d", port)}
	}
	warnings := scanWarnings(found)
	if a.json {
		return output.JSON(a.env.Stdout, "ports.inspect", inspectResult{
			Port: port, Listeners: listenersJSON(found.Listeners, true), Published: publishedToJSON(found.Detached),
		}, warnings...)
	}
	if _, err := fmt.Fprint(a.env.Stdout, inspectText(found)); err != nil {
		return err
	}
	return a.printWarnings(warnings)
}

func scanWarnings(r ports.Result) []string {
	var out []string
	hidden := func(l ports.Listener) bool { return l.Reason == ports.ReasonPermission }
	if slices.ContainsFunc(r.Listeners, hidden) {
		out = append(out, hiddenOwnerHint())
	}
	// Not using Docker is normal and needs no warning.
	if r.DockerErr != nil && !errors.Is(r.DockerErr, ports.ErrNoDocker) {
		out = append(out, "Containers could not be checked: "+output.Clean(r.DockerErr.Error()))
	}
	return out
}

func (a *app) printWarnings(warnings []string) error {
	for _, w := range warnings {
		if _, err := fmt.Fprintf(a.env.Stderr, "\nNote: %s\n", w); err != nil {
			return err
		}
	}
	return nil
}

func scanText(r ports.Result, requested []uint16) string {
	found := r.Listeners
	var b strings.Builder
	if len(found) > 0 {
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "PORT\tPROTO\tADDRESS\tPID\tOWNER\tUSER")
		for _, l := range found {
			pid, name := ownerText(l)
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", l.Port, l.Protocol, l.Address, pid, name, userText(l.User, l.UID))
		}
		_ = tw.Flush() // a strings.Builder cannot fail
	}

	if len(r.Detached) > 0 {
		if len(found) > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("Published by Docker, with no matching socket on this machine:\n")
		for _, d := range r.Detached {
			fmt.Fprintf(&b, "  %d/%s  container %s\n", d.Port, d.Protocol, output.Clean(d.Container.Name))
		}
	}

	var unused []string
	for _, p := range requested {
		if slices.ContainsFunc(r.Detached, func(d ports.PublishedPort) bool { return d.Port == p }) {
			continue
		}
		if !slices.ContainsFunc(found, func(l ports.Listener) bool { return l.Port == p }) {
			unused = append(unused, strconv.Itoa(int(p)))
		}
	}
	switch {
	case len(unused) > 0:
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "Nothing listening on: %s\n", strings.Join(unused, ", "))
	case b.Len() == 0:
		b.WriteString("No listening ports found.\n")
	}
	return b.String()
}

// ownerText returns the PID and owner columns.
func ownerText(l ports.Listener) (pid, owner string) {
	switch l.Owner() {
	case ports.OwnerContainer:
		return "-", "container " + output.Clean(l.Container.Name)
	case ports.OwnerProcess:
		owner = output.Clean(l.Processes[0].Name)
		if more := len(l.Processes) - 1; more > 0 {
			owner += fmt.Sprintf(" (+%d more)", more)
		}
		return strconv.Itoa(l.Processes[0].PID), owner
	default:
		return "-", "(unknown)"
	}
}

func inspectText(r ports.Result) string {
	var b strings.Builder
	for i, l := range r.Listeners {
		if i > 0 {
			b.WriteByte('\n')
		}
		state := "listening"
		if l.Protocol == ports.UDP {
			state = "bound"
		}
		fmt.Fprintf(&b, "Port %d/%s on %s (%s)\n", l.Port, l.Protocol, l.Address, state)
		line := func(label, value string) {
			if value != "" {
				fmt.Fprintf(&b, "    %-12s%s\n", label, output.Clean(value))
			}
		}
		if c := l.Container; c != nil {
			fmt.Fprintf(&b, "  Container %s\n", output.Clean(c.Name))
			line("Image", c.Image)
			line("ID", c.ID[:min(12, len(c.ID))])
			line("Project", c.Project)
			continue // any process here is only Docker's forwarder
		}
		if len(l.Processes) == 0 {
			fmt.Fprintf(&b, "  Owner unknown: %s\n  Socket user: %s\n", reasonText(l.Reason), userText(l.User, l.UID))
		}
		for _, p := range l.Processes {
			fmt.Fprintf(&b, "  Process %d: %s\n", p.PID, output.Clean(p.Name))
			line("User", userText(p.User, p.UID))
			line("Executable", p.Executable)
			line("Command", strings.Join(ports.MaskArgs(p.Args), " "))
			line("Service", p.Service)
			line("Parent", strconv.Itoa(p.ParentPID))
			if !p.StartedAt.IsZero() {
				line("Started", p.StartedAt.Local().Format("2006-01-02 15:04:05"))
			}
		}
	}
	for _, d := range r.Detached {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "Port %d/%s is also published by Docker, with no matching socket on this machine\n  Container %s\n    %-12s%s\n",
			d.Port, d.Protocol, output.Clean(d.Container.Name), "Image", output.Clean(d.Container.Image))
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
	switch {
	case name == "" && uid == ports.NoUID:
		return "(unknown)"
	case name == "":
		return fmt.Sprintf("uid %d", uid)
	}
	return output.Clean(name)
}

// The types below are the documented JSON format.

type scanResult struct {
	Scope     scope           `json:"scope"`
	Listeners []listenerJSON  `json:"listeners"`
	Published []publishedJSON `json:"published_without_listener"`
}

type scope struct {
	All       bool             `json:"all"`
	Ports     []uint16         `json:"ports"`
	Protocols []ports.Protocol `json:"protocols"`
}

type inspectResult struct {
	Port      uint16          `json:"port"`
	Listeners []listenerJSON  `json:"listeners"`
	Published []publishedJSON `json:"published_without_listener"`
}

type publishedJSON struct {
	Protocol  ports.Protocol `json:"protocol"`
	Address   string         `json:"address"`
	Port      uint16         `json:"port"`
	Container *containerJSON `json:"container"`
}

type containerJSON struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	Project string `json:"project"`
}

type listenerJSON struct {
	Protocol  ports.Protocol  `json:"protocol"`
	Address   string          `json:"address"`
	Port      uint16          `json:"port"`
	OwnerKind ports.OwnerKind `json:"owner_kind"`
	UID       *uint32         `json:"uid"`
	User      string          `json:"user"`
	Processes []processJSON   `json:"processes"`
	Container *containerJSON  `json:"container"`
	Reason    ports.Reason    `json:"reason"`
}

type processJSON struct {
	PID        int      `json:"pid"`
	ParentPID  int      `json:"parent_pid"`
	Name       string   `json:"name"`
	Executable string   `json:"executable"`
	UID        *uint32  `json:"uid"`
	User       string   `json:"user"`
	StartedAt  string   `json:"started_at"`
	Service    string   `json:"service"`
	Command    []string `json:"command,omitempty"`
}

func listenersJSON(found []ports.Listener, withCommand bool) []listenerJSON {
	out := make([]listenerJSON, 0, len(found))
	for _, l := range found {
		j := listenerJSON{
			Protocol: l.Protocol, Address: l.Address.String(), Port: l.Port, OwnerKind: l.Owner(),
			UID: toUID(l.UID), User: l.User, Processes: []processJSON{}, Container: toContainerJSON(l.Container), Reason: l.Reason,
		}
		for _, p := range l.Processes {
			j.Processes = append(j.Processes, toProcessJSON(p, withCommand))
		}
		out = append(out, j)
	}
	return out
}

func toUID(uid uint32) *uint32 {
	if uid == ports.NoUID {
		return nil
	}
	return &uid
}

func toProcessJSON(p ports.Process, withCommand bool) processJSON {
	out := processJSON{
		PID: p.PID, ParentPID: p.ParentPID, Name: p.Name, Executable: p.Executable, UID: toUID(p.UID), User: p.User, Service: p.Service,
	}
	if !p.StartedAt.IsZero() {
		out.StartedAt = p.StartedAt.UTC().Format(time.RFC3339)
	}
	if withCommand {
		out.Command = ports.MaskArgs(p.Args)
	}
	return out
}

func toContainerJSON(c *ports.Container) *containerJSON {
	if c == nil {
		return nil
	}
	return &containerJSON{ID: c.ID, Name: c.Name, Image: c.Image, Project: c.Project}
}

func publishedToJSON(ps []ports.PublishedPort) []publishedJSON {
	out := make([]publishedJSON, 0, len(ps))
	for _, p := range ps {
		out = append(out, publishedJSON{p.Protocol, p.Address.String(), p.Port, toContainerJSON(&p.Container)})
	}
	return out
}

func emptyIfNil(p []uint16) []uint16 {
	if p == nil {
		return []uint16{}
	}
	return p
}
