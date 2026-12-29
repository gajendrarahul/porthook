package replay

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/server"
	"github.com/gajendrarahul/porthook/internal/webhook/signature"
)

// dns answers each lookup of a host with the next list of addresses.
type dns map[string][][]string

func (d dns) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	answers := d[host]
	if len(answers) == 0 {
		return nil, errors.New("no such host")
	}
	if len(answers) > 1 {
		d[host] = answers[1:]
	}
	var out []netip.Addr
	for _, a := range answers[0] {
		out = append(out, netip.MustParseAddr(a))
	}
	return out, nil
}

func service(r Resolver) Service {
	return Service{Resolver: r, Timeout: 5 * time.Second, Now: time.Now}
}

func captured() webhook.Request {
	return webhook.Request{
		Summary: webhook.Summary{ID: "abc", Method: "POST", Target: "/hook?a=1", Host: "evil.example"},
		Header: http.Header{
			"Content-Type": {"application/json"}, "X-Two": {"1", "2"}, "Authorization": {"Bearer s3cret"}, "Connection": {"X-Hop, close"},
			"X-Hop": {"1"}, "Content-Length": {"999"}, "Transfer-Encoding": {"chunked"},
		},
		Body: []byte(`{"a":1}`),
	}
}

type memory struct {
	mu   sync.Mutex
	reqs []webhook.Request
}

func (m *memory) Record(_ context.Context, r webhook.Request) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reqs = append(m.reqs, r)
	return nil
}

// receiver captures what is sent to it, using our own capture server.
func receiver(t *testing.T) (*memory, string) {
	t.Helper()
	m := &memory{}
	srv := httptest.NewServer(server.Handler(server.Options{
		Recorder: m, Log: slog.New(slog.DiscardHandler), Status: 200, MaxBody: 1 << 20, MaxConcurrent: 4,
	}))
	t.Cleanup(srv.Close)
	return m, srv.URL
}

func send(t *testing.T, s Service, r webhook.Request, o Options) webhook.Attempt {
	t.Helper()
	p, err := s.Prepare(t.Context(), r, o)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Send(t.Context(), p, false)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestReplayIsFaithful(t *testing.T) {
	m, url := receiver(t)
	r := captured()
	r.Method = "PURGE"
	r.Body = make([]byte, 100_000)
	_, _ = rand.Read(r.Body)
	for _, target := range []string{"/hook?a=1&b=%zz&&c", "/a//b/../c%2Fd", "//double/slash?x", "/", "/trailing?"} {
		r.Target = target
		before := fmt.Sprintf("%+v", r)
		a := send(t, service(nil), r, Options{To: url})
		if fmt.Sprintf("%+v", r) != before {
			t.Fatal("the captured request was changed")
		}
		got := m.reqs[len(m.reqs)-1]
		if a.Status != 200 || got.Method != "PURGE" || got.Target != target || !bytes.Equal(got.Body, r.Body) {
			t.Errorf("%s: status %d, got %+v", target, a.Status, got.Summary)
		}
		want := http.Header{"Content-Type": {"application/json"}, "X-Two": {"1", "2"}, "Authorization": {"Bearer s3cret"}, "Content-Length": {"100000"}, "Connection": {"close"}}
		if !reflect.DeepEqual(got.Header, want) {
			t.Errorf("headers = %v", got.Header)
		}
		if strings.Contains(got.Host, "evil") {
			t.Errorf("host = %s", got.Host)
		}
	}
}

func TestTarget(t *testing.T) {
	for _, tt := range []struct{ to, captured, want string }{
		{"http://h", "/a?b=1", "/a?b=1"},
		{"http://h/", "/a?b=1", "/a?b=1"},
		{"http://h/x", "/a?b=1", "/x?b=1"},
		{"http://h/x", "/a", "/x"},
		{"http://h/x?y=2", "/a?b=1", "/x?y=2"},
		{"http://h?y=2", "/a?b=1", "/?y=2"},
		{"http://h/x%2Fy", "/a", "/x%2Fy"},
		{"http://h", "http://evil.example/a?b=1", "/a?b=1"},
		{"http://h", "*", "/"},
	} {
		u, _ := url.Parse(tt.to)
		if got := Target(u, tt.captured); got != tt.want {
			t.Errorf("Target(%s, %s) = %s, want %s", tt.to, tt.captured, got, tt.want)
		}
	}
}

func TestHeaderChanges(t *testing.T) {
	m, url := receiver(t)
	p, err := service(nil).Prepare(t.Context(), captured(), Options{
		To: url, Remove: []string{"x-two"}, Set: http.Header{"content-type": {"text/plain"}, "X-New": {"a", "b"}, "Host": {"app.test"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service(nil).Send(t.Context(), p, false); err != nil {
		t.Fatal(err)
	}
	got := m.reqs[0]
	if got.Header.Get("X-Two") != "" || got.Header.Get("Content-Type") != "text/plain" || len(got.Header["X-New"]) != 2 || got.Host != "app.test" {
		t.Errorf("got host %s, %v", got.Host, got.Header)
	}
	if !slices.Equal(p.Overridden, []string{"Content-Type", "Host", "X-New", "X-Two"}) {
		t.Errorf("overridden = %v", p.Overridden)
	}
}

func TestDestinationPolicy(t *testing.T) {
	const free, ask = "free", "ask"
	d := dns{
		"localhost": {{"::1", "127.0.0.1"}}, "app.test": {{"127.0.0.1"}}, "lan.test": {{"192.168.1.5"}}, "www.test": {{"8.8.8.8"}},
		"meta.test": {{"169.254.169.254"}}, "mixed.test": {{"127.0.0.1", "8.8.8.8"}}, "sneaky.test": {{"127.0.0.1", "169.254.169.254"}},
		"OK.test": {{"10.0.0.1"}},
	}
	s := service(d)
	s.AllowedHosts = []string{"ok.TEST.", "meta.test"}
	for to, want := range map[string]any{
		"http://localhost:1": free, "http://127.0.0.1": free, "http://127.8.8.8": free, "http://[::1]:80": free, "http://app.test": free,
		"http://[::ffff:127.0.0.1]": free, "http://OK.test": free,
		"http://lan.test": ask, "https://www.test": ask, "http://mixed.test": ask, "http://10.1.2.3": ask, "http://[fd00::1]": ask,
		"http://[::ffff:10.0.0.1]": ask, "http://100.64.0.1": ask,
		"http://meta.test": ErrBlocked, "http://sneaky.test": ErrBlocked, "http://169.254.169.254": ErrBlocked,
		"http://[::ffff:169.254.169.254]": ErrBlocked, "http://[fe80::1%25eth0]": ErrBlocked, "http://0.0.0.0": ErrBlocked, "http://[::]": ErrBlocked,
		"http://224.0.0.1": ErrBlocked, "http://255.255.255.255": ErrBlocked, "http://[fd00:ec2::254]": ErrBlocked, "http://100.100.100.200": ErrBlocked,
		"http://[64:ff9b::a9fe:a9fe]": ErrBlocked, "http://[2002:7f00:1::]": ErrBlocked, "http://[::7f00:1]": ErrBlocked,
		"localhost:8000": ErrDestination, "ftp://localhost": ErrDestination, "http://": ErrDestination, "file:///etc/passwd": ErrDestination,
		"http://user:pw@localhost": ErrDestination, "http://localhost:99999": ErrDestination, "http://localhost:0": ErrDestination, "http://a b": ErrDestination, "": ErrDestination,
	} {
		p, err := s.Prepare(t.Context(), captured(), Options{To: to})
		if wantErr, isErr := want.(error); isErr {
			if !errors.Is(err, wantErr) {
				t.Errorf("%s: got %v, want %v", to, err, wantErr)
			} else if strings.Contains(err.Error(), "pw") {
				t.Errorf("error repeats a password: %v", err)
			}
			continue
		}
		if err != nil || p.NeedsApproval != (want == ask) {
			t.Errorf("%s: approval %v, error %v; want %v", to, p.NeedsApproval, err, want)
			continue
		}
		if want == ask {
			if a, err := s.Send(t.Context(), p, false); !errors.Is(err, ErrNotApproved) || a.ID != "" {
				t.Errorf("%s: sent without approval: %v", to, err)
			}
		}
	}
}

// The second answer must not matter, because there must not be a second lookup.
func TestDNSChangeAfterCheck(t *testing.T) {
	m, dest := receiver(t)
	u, _ := url.Parse(dest)
	d := dns{"app.test": {{"127.0.0.1"}, {"169.254.169.254"}}}
	if a := send(t, service(d), captured(), Options{To: "http://app.test:" + u.Port()}); a.Status != 200 || len(m.reqs) != 1 {
		t.Errorf("got %+v", a)
	}
	if len(d["app.test"]) != 1 || d["app.test"][0][0] != "169.254.169.254" {
		t.Error("the host was looked up more than once")
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	m, other := receiver(t)
	for _, code := range []int{301, 302, 307, 308} {
		srv := httptest.NewServer(http.RedirectHandler(other, code))
		a := send(t, service(nil), captured(), Options{To: srv.URL})
		srv.Close()
		if a.Status != code || a.Header.Get("Location") != other || a.Succeeded() {
			t.Errorf("got %+v", a)
		}
	}
	if len(m.reqs) != 0 {
		t.Error("the redirect was followed")
	}
}

func TestProxyIsIgnored(t *testing.T) {
	proxy, proxyURL := receiver(t)
	t.Setenv("HTTP_PROXY", proxyURL)
	t.Setenv("http_proxy", proxyURL)
	_, dest := receiver(t)
	d := dns{"app.test": {{"127.0.0.1"}}}
	u, _ := url.Parse(dest)
	send(t, service(d), captured(), Options{To: "http://app.test:" + u.Port()})
	if len(proxy.reqs) != 0 {
		t.Error("the proxy was used")
	}
}

func TestCredentialsStayLocal(t *testing.T) {
	d := dns{"www.test": {{"8.8.8.8"}}}
	r := captured()
	r.Header.Set("X-Api-Key", "k")
	r.Header.Set("X-Hub-Signature-256", "sha256=00")
	p, err := service(d).Prepare(t.Context(), r, Options{To: "http://www.test", Set: http.Header{"X-Api-Key": {"mine"}}})
	if err != nil {
		t.Fatal(err)
	}
	if p.header.Get("Authorization") != "" || !slices.Equal(p.Withheld, []string{"Authorization", "X-Api-Key"}) {
		t.Errorf("withheld %v, headers %v", p.Withheld, p.header)
	}
	if p.header.Get("X-Api-Key") != "mine" || p.header.Get("X-Hub-Signature-256") == "" {
		t.Errorf("a chosen header or the signature is missing: %v", p.header)
	}
	p, err = service(d).Prepare(t.Context(), r, Options{To: "http://www.test", SendCredentials: true})
	if err != nil || p.header.Get("Authorization") == "" || len(p.Withheld) != 0 {
		t.Errorf("credentials not sent on request: %v, %v", p.header, err)
	}
}

func TestSignatureModes(t *testing.T) {
	_, url := receiver(t)
	now := time.Unix(1700000000, 0)
	s := service(nil)
	s.Now = func() time.Time { return now }
	profile := signature.Profile{Name: "s", Scheme: signature.Stripe, Secret: "whsec_x"}
	r := captured()
	if err := signature.Sign(r.Header, r.Body, profile, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		o       Options
		mode    webhook.SignatureMode
		expired bool
	}{
		{Options{}, webhook.SignatureOriginal, true},
		{Options{Resign: &profile}, webhook.SignatureResigned, false},
		{Options{Remove: []string{"stripe-signature"}}, webhook.SignatureNone, false},
		{Options{Set: http.Header{"Stripe-Signature": {"mine"}}}, webhook.SignatureOverridden, false},
	} {
		tt.o.To = url
		p, err := s.Prepare(t.Context(), r, tt.o)
		if err != nil || p.Signature != tt.mode || p.Expired != tt.expired {
			t.Errorf("want %s: got %s, expired %v, %v", tt.mode, p.Signature, p.Expired, err)
		}
		if tt.mode == webhook.SignatureResigned {
			c, _ := signature.Inspect(p.header, p.body, []signature.Profile{profile})
			if c.Status != signature.Valid || c.Expired(now) {
				t.Errorf("new signature: %+v", c)
			}
		}
	}
}

func TestResponseIsLimitedAndRedacted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "s3cret")
		w.WriteHeader(500)
		_, _ = io.WriteString(w, strings.Repeat("x", MaxResponseBody+1))
	}))
	defer srv.Close()
	r := captured()
	r.Target = "/?token=s3cret"
	a := send(t, service(nil), r, Options{To: srv.URL})
	if a.Status != 500 || a.Succeeded() || len(a.Body) != MaxResponseBody || !a.Truncated || strings.Contains(fmt.Sprintf("%+v", a), "s3cret") {
		t.Errorf("got status %d, %d bytes, URL %s, %v", a.Status, len(a.Body), a.URL, a.Header)
	}
}

func TestCertificatesAreVerified(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, 0)
	srv.StartTLS()
	defer srv.Close()
	s := service(nil)
	p, err := s.Prepare(t.Context(), captured(), Options{To: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := s.Send(t.Context(), p, false); err == nil || !strings.Contains(a.Error, "certificate") {
		t.Errorf("got %+v, %v", a, err)
	}
}

func TestSecretInURLIsNoticed(t *testing.T) {
	d := dns{"www.test": {{"8.8.8.8"}}, "app.test": {{"127.0.0.1"}}}
	r := captured()
	r.Target = "/?token=x"
	for to, want := range map[string]bool{"http://www.test": true, "http://app.test": false} {
		if p, err := service(d).Prepare(t.Context(), r, Options{To: to}); err != nil || p.SecretInURL != want {
			t.Errorf("%s: got %v, %v", to, p.SecretInURL, err)
		}
	}
}

func TestFailuresAreAttempts(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close() // accepts connections but never answers
	r := captured()
	r.Target = "/?token=s3cret"
	s := service(nil)
	s.Timeout = 100 * time.Millisecond
	p, err := s.Prepare(t.Context(), r, Options{To: "http://" + l.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Send(t.Context(), p, false)
	if !errors.Is(err, ErrTimeout) || a.ID == "" || a.Error == "" || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("timeout: %+v, %v", a, err)
	}
	_ = l.Close()
	if a, err = s.Send(t.Context(), p, false); err == nil || a.Error == "" || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("refused: %+v, %v", a, err)
	}
}
