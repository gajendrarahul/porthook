package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/gajendrarahul/porthook/internal/config"
	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/view"
	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/forward"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
	"github.com/gajendrarahul/porthook/internal/webhook/server"
	"github.com/gajendrarahul/porthook/internal/webhook/store"
)

// windowsAddrInUse is WSAEADDRINUSE, which package syscall does not translate.
const windowsAddrInUse = syscall.Errno(10048)

var errRemoteBind = errors.New("this address can be reached from other machines; add --allow-remote if you mean it")

type listenFlags struct {
	host        string
	port        int
	status      int
	maxBody     string
	allowRemote bool
	forward     forwardFlags
}

func (a *app) listenCommand() *cobra.Command {
	var f listenFlags
	cmd := &cobra.Command{
		Use:   "listen",
		Short: "Capture incoming webhooks",
		Long: "Capture every request sent to a local address until you press Ctrl+C.\n\n" +
			"To receive webhooks from the internet, point a tunnel such as cloudflared, ngrok or the\n" +
			"Stripe CLI at the address shown.\n\n" +
			"With --forward-to, each request is also sent to your application once it has been saved.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return a.runListen(cmd, f) },
	}
	cmd.Flags().StringVar(&f.host, "host", "", "address to listen on (default: webhook.host setting)")
	cmd.Flags().IntVar(&f.port, "port", 0, "port to listen on; 0 picks a free one (default: webhook.port setting)")
	cmd.Flags().IntVar(&f.status, "status", 0, "HTTP status to answer with (default: webhook.response_status setting)")
	cmd.Flags().StringVar(&f.maxBody, "max-body", "", "largest body to accept, such as 5MiB (default: webhook.max_body_size setting)")
	cmd.Flags().BoolVar(&f.allowRemote, "allow-remote", false, "allow an address that other machines can reach")
	cmd.Flags().StringVar(&f.forward.to, "forward-to", "", "also send each request to this URL")
	cmd.Flags().StringArrayVar(&f.forward.allowHosts, "allow-host", nil, "approve this host for --forward-to (repeatable)")
	cmd.Flags().BoolVar(&f.forward.sendCredentials, "send-credentials", false, "forward credential headers to other machines too")
	return cmd
}

func (a *app) runListen(cmd *cobra.Command, f listenFlags) error {
	cfg, log, err := a.load(cmd)
	if err != nil {
		return err
	}
	w := cfg.Webhook
	host, port, status, maxBody := w.Host.Value, w.Port.Value, w.ResponseStatus.Value, w.MaxBodySize.Value
	changed := cmd.Flags().Changed
	if changed("host") {
		if host = f.host; host == "" {
			return usageError{errors.New("--host must not be empty")}
		}
	}
	if changed("port") {
		if port = f.port; port < 0 || port > 65535 {
			return usageError{fmt.Errorf("--port: %d is out of range (0-65535)", port)}
		}
	}
	if changed("status") {
		if status, err = config.CheckStatus(f.status); err != nil {
			return usageError{fmt.Errorf("--status: %w", err)}
		}
	}
	if changed("max-body") {
		if maxBody, err = config.ParseSize(f.maxBody); err != nil {
			return usageError{fmt.Errorf("--max-body: %w", err)}
		}
	}

	if err := f.forward.check(changed); err != nil {
		return usageError{err}
	}

	ctx := cmd.Context()
	addr, err := listenAddr(ctx, host, f.allowRemote)
	if err != nil {
		return err
	}
	path, err := a.databasePath()
	if err != nil {
		return err
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(addr.String(), strconv.Itoa(port)))
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, windowsAddrInUse) {
			return fmt.Errorf("port %d is already in use; see what is using it with: porthook ports inspect %d", port, port)
		}
		return fmt.Errorf("listen: %w", err)
	}
	defer l.Close() // the server also closes it; closing twice is harmless

	var target replay.Destination
	service := a.replayService(cfg)
	if f.forward.to != "" {
		service.AllowedHosts = slices.Concat(service.AllowedHosts, f.forward.allowHosts)
		if target, err = a.approveForwarding(ctx, &service, l.Addr(), f.forward); err != nil {
			return err
		}
	}

	s, err := store.Create(ctx, path, store.Retention{
		MaxAge: w.MaxAge.Value, MaxRequests: w.MaxRequests.Value, MaxTotalSize: w.MaxTotalSize.Value,
	})
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.Expire(ctx); err != nil {
		return err
	}

	if !addr.IsLoopback() {
		if _, err := fmt.Fprintln(a.env.Stderr, "Warning: other machines can send requests to this listener."); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(a.env.Stderr, "Listening on http://%s (press Ctrl+C to stop)\n", l.Addr()); err != nil {
		return err
	}

	r := &reporter{app: a, redact: webhook.NewRedactor(w.RedactHeaders.Value)}
	stopForwarding := func() {}
	if f.forward.to != "" {
		if err := a.announceForwarding(target); err != nil {
			return err
		}
		r.forwarder = forward.New(forward.Options{
			Store: s, Replay: service, To: f.forward.to, SendCredentials: f.forward.sendCredentials, Grace: forwardGrace, OnResult: r.forwarded,
		}, forward.MaxWaiting)
		stopForwarding = inBackground(ctx, r.forwarder.Run)
	}
	defer stopForwarding() // before the database is closed
	err = server.Serve(ctx, l, server.Handler(server.Options{
		Recorder: s, Log: log, Status: status, MaxBody: maxBody, MaxConcurrent: w.MaxConcurrent.Value,
		DropHeaders: w.DropHeaders.Value, OnCapture: r.report,
	}), log)
	if err != nil {
		return err
	}
	stopForwarding()
	_, err = fmt.Fprintf(a.env.Stderr, "\nStopped. Captured %s.%s\n", requests(r.count), r.forwardSummary())
	return errors.Join(err, r.err)
}

// listenAddr resolves host to one address, refusing addresses that other
// machines can reach unless that was allowed.
func listenAddr(ctx context.Context, host string, allowRemote bool) (netip.Addr, error) {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("find address of %q: %w", host, err)
		}
		addr = addrs[0]
		for _, other := range addrs { // prefer IPv4, which most tools try first
			if other.Unmap().Is4() {
				addr = other
				break
			}
		}
	}
	addr = addr.Unmap()
	if !addr.IsLoopback() && !allowRemote {
		return netip.Addr{}, fmt.Errorf("refusing to listen on %s: %w", addr, errRemoteBind)
	}
	return addr, nil
}

// reporter prints captures one at a time.
type reporter struct {
	app    *app
	redact webhook.Redactor

	mu    sync.Mutex
	count int64
	err   error // first failure to print; captures continue

	forwarder                   *forward.Forwarder // nil if forwarding is off
	accepted, refused, notSent  int64
	saidWithheld, saidNotStored bool
	saidSecretInURL             bool
}

func (r *reporter) report(s webhook.Summary) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.count++
	r.print(s)
	if r.forwarder == nil {
		return
	}
	// Queued after printing, so that the result always comes below the capture.
	if err := r.forwarder.Add(s.ID); err != nil {
		r.skipped(forward.Result{RequestID: s.ID, Skipped: forward.QueueFull, Err: err})
	}
}

func (r *reporter) print(s webhook.Summary) {
	if r.err != nil {
		return
	}
	target := r.redact.Target(s.Target)
	if r.app.json {
		r.err = output.JSONLine(r.app.env.Stdout, "webhook.captured", toSummaryJSON(s, target))
		return
	}
	_, r.err = fmt.Fprintf(r.app.env.Stdout, "%s  %s  %s %s  %s\n", s.ReceivedAt.Local().Format("15:04:05"), s.ID,
		output.Clean(s.Method), view.Shorten(output.Clean(target), 80), config.FormatSize(s.Size))
}
