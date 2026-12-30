// Package replay sends captured requests again.
package replay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/signature"
)

// MaxResponseBody is how much of a response is kept.
const MaxResponseBody = 64 << 10

// ErrTimeout means that the destination did not answer in time.
var ErrTimeout = errors.New("the destination did not answer in time")

// Options says how to replay a request.
type Options struct {
	To              string // destination URL
	Set             http.Header
	Remove          []string
	Resign          *signature.Profile
	SendCredentials bool // also to other machines
}

// Hostname returns the host of the destination, without its port.
func (p Plan) Hostname() string { return (&url.URL{Host: p.dest.host}).Hostname() }

// Service replays requests.
type Service struct {
	Resolver     Resolver
	AllowedHosts []string // approved in advance
	Redactor     webhook.Redactor
	Timeout      time.Duration
	Now          func() time.Time
}

// Plan is a replay that is ready to send. Preparing it sends nothing.
type Plan struct {
	RequestID string
	Method    string
	URL       string // for display, with secrets hidden
	Addresses []netip.Addr
	// NeedsApproval means that the user must agree to the destination.
	NeedsApproval bool
	Signature     webhook.SignatureMode
	// Expired means that the original signature is too old for its receiver.
	Expired bool
	// Withheld names credential headers that will not be sent, because the
	// destination is another machine.
	Withheld   []string
	NotStored  []string // headers that the capture does not contain
	Overridden []string // names of headers set or removed by the user
	// SecretInURL means that a query parameter that looks secret goes to
	// another machine.
	SecretInURL bool

	dest   destination
	target string
	header http.Header
	host   string
	body   []byte
}

// connectionHeaders describe one connection or the size of a message, so they
// are not copied and cannot be overridden.
var connectionHeaders = []string{
	"Connection", "Content-Length", "Expect", "Keep-Alive", "Proxy-Authenticate", "Proxy-Connection", "Te", "Trailer",
	"Transfer-Encoding", "Upgrade",
}

// CanOverride reports whether the user may set or remove a header.
func CanOverride(name string) bool {
	return !slices.Contains(connectionHeaders, http.CanonicalHeaderKey(name))
}

// Headers returns the captured headers that belong to the message itself.
func Headers(h http.Header) http.Header {
	out := h.Clone()
	if out == nil {
		out = http.Header{}
	}
	for _, v := range h["Connection"] {
		for name := range strings.SplitSeq(v, ",") {
			out.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range append([]string{"Host"}, connectionHeaders...) {
		out.Del(name)
	}
	return out
}

// Target combines a destination URL with a captured path and query. A URL
// without a path gets the captured ones. A URL with a path is used as it is,
// with the captured query if it has none.
func Target(u *url.URL, captured string) string {
	captured = originForm(captured)
	_, query, hasQuery := strings.Cut(captured, "?")
	path := u.EscapedPath()
	switch {
	case u.RawQuery != "" || u.ForceQuery:
		if path == "" {
			path = "/"
		}
		return path + "?" + u.RawQuery
	case path == "" || path == "/":
		return captured
	case hasQuery:
		return path + "?" + query
	default:
		return path
	}
}

// originForm reduces unusual request targets, such as "*" and full URLs, to a
// path. The host in a captured request never decides where a replay goes.
func originForm(target string) string {
	if strings.HasPrefix(target, "/") {
		return target
	}
	if u, err := url.Parse(target); err == nil && u.Host != "" {
		return u.RequestURI()
	}
	return "/"
}

// Destination describes where requests would go.
type Destination struct {
	URL           string // for display, with secrets hidden
	Hostname      string
	Addresses     []netip.AddrPort
	NeedsApproval bool
	Local         bool // on this machine
	// AnyPath means that the captured path decides where a request goes.
	AnyPath bool
}

// Check checks a destination without a request, and sends nothing. The answer
// may change later, so Prepare checks again for each request.
func (s Service) Check(ctx context.Context, to string) (Destination, error) {
	u, dest, approved, err := s.check(ctx, to)
	if err != nil {
		return Destination{}, err
	}
	d := Destination{
		URL: dest.scheme + "://" + dest.host, Hostname: u.Hostname(), NeedsApproval: !approved, Local: dest.local,
		AnyPath: strings.TrimSuffix(u.EscapedPath(), "/") == "" && u.RawQuery == "" && !u.ForceQuery,
	}
	if !d.AnyPath {
		d.URL += s.Redactor.Target(Target(u, "/"))
	}
	for _, a := range dest.addrs {
		d.Addresses = append(d.Addresses, netip.AddrPortFrom(a, dest.port))
	}
	return d, nil
}

// check looks a destination up and applies the rules for it.
func (s Service) check(ctx context.Context, to string) (u *url.URL, d destination, approved bool, err error) {
	if u, err = ParseURL(to); err != nil {
		return nil, d, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	if d, err = resolve(ctx, s.Resolver, u); err != nil {
		return nil, d, false, err
	}
	approved = d.local || slices.ContainsFunc(s.AllowedHosts, func(h string) bool { return sameHost(h, u.Hostname()) })
	return u, d, approved, nil
}

// Prepare checks the destination and builds the request.
func (s Service) Prepare(ctx context.Context, r webhook.Request, o Options) (Plan, error) {
	u, dest, approved, err := s.check(ctx, o.To)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{
		RequestID: r.ID, Method: r.Method, Addresses: dest.addrs, dest: dest, body: r.Body,
		target: Target(u, r.Target), header: Headers(r.Header),
	}
	p.URL = dest.scheme + "://" + dest.host + s.Redactor.Target(p.target)
	p.SecretInURL = !dest.local && s.Redactor.Target(p.target) != p.target
	p.NotStored = r.DroppedHeaders
	p.NeedsApproval = !approved

	if !dest.local && !o.SendCredentials {
		for name := range p.header {
			if s.Redactor.IsCredential(name) {
				p.header.Del(name)
				p.Withheld = append(p.Withheld, name)
			}
		}
		slices.Sort(p.Withheld)
	}
	for _, name := range o.Remove {
		p.header.Del(name)
		p.Overridden = append(p.Overridden, http.CanonicalHeaderKey(name))
	}
	for name, values := range o.Set {
		if name = http.CanonicalHeaderKey(name); name == "Host" {
			p.host = values[0]
		} else {
			p.header[name] = slices.Clone(values)
		}
		p.Overridden = append(p.Overridden, name)
	}
	slices.Sort(p.Overridden)
	p.Overridden = slices.Compact(p.Overridden)

	return p, s.sign(&p, o.Resign)
}

func (s Service) sign(p *Plan, resign *signature.Profile) error {
	if resign != nil {
		p.Signature = webhook.SignatureResigned
		return signature.Sign(p.header, p.body, *resign, s.Now())
	}
	check, ok := signature.Inspect(p.header, p.body, nil)
	switch {
	case !ok:
		p.Signature = webhook.SignatureNone
	case slices.Contains(p.Overridden, check.Scheme.Headers()[0]):
		p.Signature = webhook.SignatureOverridden
	default:
		p.Signature = webhook.SignatureOriginal
	}
	p.Expired = ok && check.Expired(s.Now())
	return nil
}

// Send sends a prepared request. An error means that nothing was sent; if the
// connection fails, that is recorded in the attempt, and returned as well.
func (s Service) Send(ctx context.Context, p Plan, approved bool) (webhook.Attempt, error) {
	if p.NeedsApproval && !approved {
		return webhook.Attempt{}, ErrNotApproved
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	req, err := p.request(ctx)
	if err != nil {
		return webhook.Attempt{}, err
	}
	client := &http.Client{
		Transport: &http.Transport{
			// No proxy: it would connect on our behalf, without our checks.
			DialContext:        p.dest.dial,
			DisableCompression: true, // or the body would be changed on arrival
			DisableKeepAlives:  true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	a := webhook.Attempt{
		ID: webhook.NewID(), RequestID: p.RequestID, StartedAt: s.Now(), URL: p.URL, Signature: p.Signature, Overridden: p.Overridden,
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err == nil {
		defer resp.Body.Close()
		a.Status, a.Header = resp.StatusCode, s.Redactor.Header(resp.Header)
		a.Body, err = io.ReadAll(io.LimitReader(resp.Body, MaxResponseBody+1))
		if len(a.Body) > MaxResponseBody {
			a.Body, a.Truncated = a.Body[:MaxResponseBody], true
		}
	}
	a.Duration = time.Since(start)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err // the outer text repeats the URL, secrets included
		}
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			err = fmt.Errorf("%w (%s)", ErrTimeout, s.Timeout)
		case errors.Is(err, context.Canceled):
			err = errors.New("interrupted; the destination may have received the request")
		}
		a.Error = err.Error()
		return a, fmt.Errorf("replay to %s: %w", p.URL, err)
	}
	return a, nil
}

func (p Plan) request(ctx context.Context) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, p.Method, p.dest.scheme+"://"+p.dest.host, bytes.NewReader(p.body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if strings.HasPrefix(p.target, "//") {
		// Written as opaque, this would look like a different host.
		path, query, hasQuery := strings.Cut(p.target, "?")
		req.URL.RawPath, req.URL.RawQuery, req.URL.ForceQuery = path, query, hasQuery
		if req.URL.Path, err = url.PathUnescape(path); err != nil {
			req.URL.Path = path
		}
	} else {
		req.URL.Opaque = p.target // sent exactly as it is
	}
	req.Header = p.header.Clone()
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header["User-Agent"] = []string{""} // stops Go from adding its own
	}
	if p.host != "" {
		req.Host = p.host
	}
	return req, nil
}

// dial connects to the addresses that were checked, whatever it is asked for.
func (d destination) dial(ctx context.Context, network, _ string) (net.Conn, error) {
	var errs []error
	for _, a := range d.addrs {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(a.String(), strconv.Itoa(int(d.port))))
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}
