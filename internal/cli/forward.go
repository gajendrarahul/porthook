package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gajendrarahul/porthook/internal/config"
	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/view"
	"github.com/gajendrarahul/porthook/internal/webhook/forward"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
)

// forwardGrace is how long a forward may continue after Ctrl+C. The listener
// finishes its own requests during the same time.
const forwardGrace = 10 * time.Second

var errForwardLoop = errors.New("--forward-to is the address of this listener, so requests would go round forever")

type forwardFlags struct {
	to              string
	allowHosts      []string
	sendCredentials bool
}

func (f forwardFlags) check(changed func(string) bool) error {
	if f.to == "" {
		switch {
		case changed("forward-to"):
			return errors.New("--forward-to must not be empty")
		case changed("allow-host"):
			return errors.New("--allow-host needs --forward-to")
		case changed("send-credentials"):
			return errors.New("--send-credentials needs --forward-to")
		}
		return nil
	}
	if _, err := replay.ParseURL(f.to); err != nil {
		return fmt.Errorf("--forward-to: %w", err)
	}
	for _, h := range f.allowHosts {
		if err := config.CheckHost(h); err != nil {
			return fmt.Errorf("--allow-host: %w", err)
		}
	}
	return nil
}

// approveForwarding checks the destination before any request arrives. If the
// user approves another machine, its name is added to the allowed hosts of s.
func (a *app) approveForwarding(ctx context.Context, s *replay.Service, listener net.Addr, f forwardFlags) (replay.Destination, error) {
	d, err := s.Check(ctx, f.to)
	if err != nil {
		return d, err
	}
	if reachesListener(listener, d.Addresses) {
		return d, errForwardLoop
	}
	if !d.NeedsApproval {
		return d, nil
	}
	if a.json || !a.env.Interactive {
		return d, notApprovedError{d.Hostname}
	}
	addrs := make([]string, len(d.Addresses))
	for i, addr := range d.Addresses {
		addrs[i] = addr.Addr().String()
	}
	credentials := "Credential headers will not be sent."
	if f.sendCredentials {
		credentials = "Credential headers will be sent too."
	}
	if err := a.confirm(ctx, fmt.Sprintf("Every captured request will be sent to %s (%s).\n%s\n\nThis is not your own machine. Forward requests there? [y/N] ",
		output.Clean(d.URL), strings.Join(addrs, ", "), credentials)); err != nil {
		return d, err
	}
	s.AllowedHosts = append(slices.Clone(s.AllowedHosts), d.Hostname)
	return d, nil
}

func (a *app) announceForwarding(d replay.Destination) error {
	text := "Forwarding to " + output.Clean(d.URL) + "\n"
	if d.AnyPath {
		text += "Warning: the URL has no path, so every path of this app can be reached through the listener.\n"
	}
	_, err := fmt.Fprint(a.env.Stderr, text)
	return err
}

// reachesListener reports whether one of the addresses is the listener itself.
func reachesListener(listener net.Addr, addrs []netip.AddrPort) bool {
	tcp, ok := listener.(*net.TCPAddr)
	if !ok {
		return false
	}
	self := tcp.AddrPort()
	ip := self.Addr().Unmap().WithZone("")
	return slices.ContainsFunc(addrs, func(d netip.AddrPort) bool {
		switch {
		case d.Port() != self.Port():
			return false
		case ip.IsUnspecified():
			return d.Addr().IsLoopback() || isOwnAddress(d.Addr())
		}
		return d.Addr() == ip
	})
}

func isOwnAddress(a netip.Addr) bool {
	own, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	return slices.ContainsFunc(own, func(o net.Addr) bool {
		n, ok := o.(*net.IPNet)
		if !ok {
			return false
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		return ok && ip.Unmap() == a
	})
}

// inBackground runs f until ctx is cancelled or stop is called. Stop waits for
// f to return.
func inBackground(ctx context.Context, f func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { f(ctx) })
	return func() {
		cancel()
		wg.Wait()
	}
}

type skippedJSON struct {
	RequestID string `json:"request_id"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
}

// forwarded prints what happened to one request.
func (r *reporter) forwarded(res forward.Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if res.Skipped != "" {
		r.skipped(res)
		return
	}
	a := res.Attempt
	if a.Succeeded() {
		r.accepted++
	} else {
		r.refused++
	}
	if r.err != nil {
		return
	}
	var unsaved []string
	if res.SaveErr != nil {
		unsaved = []string{"The request was sent, but the attempt is missing from the history: " + output.Clean(res.SaveErr.Error())}
	}
	if r.app.json {
		r.err = output.JSONLine(r.app.env.Stdout, "webhook.forwarded", toAttemptJSON(a), slices.Concat(view.PlanWarnings(res.Plan), unsaved)...)
		return
	}
	expired := ""
	if res.Plan.Expired {
		expired = "  (its signature had expired)"
	}
	if r.line(res.RequestID, fmt.Sprintf("-> %s  %s%s", view.Outcome(a), view.Duration(a.Duration), expired)); r.err == nil {
		r.err = r.app.printWarnings(slices.Concat(r.newWarnings(res.Plan), unsaved))
	}
}

// skipped needs the lock.
func (r *reporter) skipped(res forward.Result) {
	r.notSent++
	if r.err != nil {
		return
	}
	message := output.Clean(res.Err.Error())
	if r.app.json {
		r.err = output.JSONLine(r.app.env.Stdout, "webhook.forward_skipped", skippedJSON{res.RequestID, string(res.Skipped), message})
		return
	}
	r.line(res.RequestID, "not forwarded: "+message)
}

func (r *reporter) line(id, text string) {
	_, r.err = fmt.Fprintf(r.app.env.Stdout, "%s  %s  %s\n", time.Now().Format("15:04:05"), id, text)
}

// newWarnings returns warnings that apply to most requests only once.
func (r *reporter) newWarnings(p replay.Plan) []string {
	p.Expired = false // shown beside each result
	if r.saidWithheld {
		p.Withheld = nil
	}
	if r.saidNotStored {
		p.NotStored = nil
	}
	p.SecretInURL = p.SecretInURL && !r.saidSecretInURL
	r.saidWithheld = r.saidWithheld || len(p.Withheld) > 0
	r.saidNotStored = r.saidNotStored || len(p.NotStored) > 0
	r.saidSecretInURL = r.saidSecretInURL || p.SecretInURL
	return view.PlanWarnings(p)
}

// forwardSummary needs forwarding to have stopped.
func (r *reporter) forwardSummary() string {
	if r.forwarder == nil {
		return ""
	}
	text := fmt.Sprintf(" Forwarded %d: %d accepted, %d not accepted.", r.accepted+r.refused, r.accepted, r.refused)
	if n := r.notSent + int64(r.forwarder.Waiting()); n > 0 {
		text += fmt.Sprintf(" Not forwarded: %d.", n)
	}
	return text
}
