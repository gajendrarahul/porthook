package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/signature"
)

type dns map[string]string

func (d dns) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := d[host]; ok {
		return []netip.Addr{netip.MustParseAddr(a)}, nil
	}
	return nil, errors.New("no such host")
}

// sendable is stripe with only headers that a listener could have received.
func sendable() webhook.Request {
	r := stripe()
	r.Header.Set("Stripe-Signature", "t=1700000000,v1=00")
	r.Header.Set("X-Evil", "$(id)")
	return r
}

// receivedRequest is what a local application got from a replay.
type receivedRequest struct {
	target string
	header http.Header
	body   string
}

func receiver(t *testing.T, status int) (*[]receivedRequest, *httptest.Server) {
	t.Helper()
	var got []receivedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, receivedRequest{r.RequestURI, r.Header, string(body)})
		w.Header().Set("Set-Cookie", "hunter2")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	return &got, srv
}

func TestReplayAndHistory(t *testing.T) {
	env := seed(t, sendable())
	got, srv := receiver(t, 200)
	if h := runEnv(t, env, t.TempDir(), nil, "webhook", "history", "str"); !strings.Contains(h.stdout, "has not been replayed") {
		t.Errorf("got %+v", h)
	}
	r := runEnv(t, env, t.TempDir(), nil, "webhook", "replay", "str", "--to", srv.URL, "--header", "X-New: a:b", "--remove-header", "x-evil")
	if r.code != exitOK || !strings.HasPrefix(r.stdout, "200 OK\n") || !strings.Contains(r.stdout, `"ok": true`) || strings.Contains(r.stdout+r.stderr, "hunter2") {
		t.Errorf("got %+v", r)
	}
	if !strings.Contains(r.stderr, "Re-sign") || !strings.Contains(r.stderr, "not stored") {
		t.Errorf("warnings missing: %s", r.stderr)
	}
	one := (*got)[0]
	if one.target != "/stripe?token=hunter2&a=1" || one.header.Get("X-New") != "a:b" || one.header.Get("X-Evil") != "" || one.body != string(stripe().Body) {
		t.Errorf("received %+v", one)
	}
	h := runEnv(t, env, t.TempDir(), nil, "webhook", "history", "str")
	if h.code != exitOK || !strings.Contains(h.stdout, "200 OK") || strings.Contains(h.stdout, "hunter2") {
		t.Errorf("history: %+v", h)
	}
}

func TestReplayJSONAndFailureStatus(t *testing.T) {
	env := seed(t, github())
	_, srv := receiver(t, 500)
	config := writeConfig(t, "replay: {default_destination: '"+srv.URL+"/hook'}\n")
	r := runEnv(t, env, config, nil, "webhook", "replay", "git", "--json")
	if r.code != exitNotAccepted || !strings.Contains(r.stderr, `"not_accepted"`) {
		t.Errorf("got %+v", r)
	}
	for _, args := range [][]string{nil, {"webhook", "history", "git", "--json"}} {
		out := r.stdout
		if args != nil {
			out = runEnv(t, env, config, nil, args...).stdout
		}
		if !strings.Contains(out, `"status": 500`) || !strings.Contains(out, `"error": null`) || !strings.Contains(out, "/hook") || !json.Valid([]byte(out)) {
			t.Errorf("%v: %s", args, out)
		}
	}
}

func TestReplayConnectionFailureIsRecorded(t *testing.T) {
	env := seed(t, github())
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close() // never answers
	r := runEnv(t, env, t.TempDir(), nil, "webhook", "replay", "git", "--to", "http://"+l.Addr().String(), "--timeout", "50ms", "--json")
	if r.code != exitStillRunning || r.stdout != "" || !strings.Contains(r.stderr, `"timed_out"`) {
		t.Errorf("got %+v", r)
	}
	if h := runEnv(t, env, t.TempDir(), nil, "webhook", "history", "git"); !strings.Contains(h.stdout, "failed: the destination did not answer in time") {
		t.Errorf("history: %+v", h)
	}
}

func TestReplayResign(t *testing.T) {
	env := seed(t, sendable())
	got, srv := receiver(t, 200)
	config := writeConfig(t, "signatures: {local: {scheme: stripe, secret_env: S}, unset: {scheme: stripe, secret_env: MISSING}}\n")
	vars := map[string]string{"S": "whsec_hunter3"}
	r := runEnv(t, env, config, vars, "webhook", "replay", "str", "--to", srv.URL, "--resign", "local")
	if r.code != exitOK || !strings.Contains(r.stdout, "resigned") || strings.Contains(r.stdout+r.stderr, "hunter3") || strings.Contains(r.stderr, "Re-sign") {
		t.Fatalf("got %+v", r)
	}
	c, _ := signature.Inspect((*got)[0].header, []byte((*got)[0].body), []signature.Profile{{Name: "x", Scheme: signature.Stripe, Secret: "whsec_hunter3"}})
	if c.Status != signature.Valid {
		t.Errorf("signature: %+v", c)
	}
	for name, want := range map[string]string{"unset": "MISSING is not set", "nope": "available: local, unset"} {
		if r := runEnv(t, env, config, vars, "webhook", "replay", "str", "--to", srv.URL, "--resign", name); r.code != exitUsage || !strings.Contains(r.stderr, want) {
			t.Errorf("%s: got %+v", name, r)
		}
	}
}

func TestReplayNeedsApproval(t *testing.T) {
	env := seed(t, sendable())
	env.Resolver = dns{"staging.test": "10.0.0.1", "meta.test": "169.254.169.254"}
	r := runEnv(t, env, t.TempDir(), nil, "webhook", "replay", "str", "--to", "http://staging.test:1", "--json")
	if r.code != exitRefused || !strings.Contains(r.stderr, "destination_not_approved") || !strings.Contains(r.stderr, "--allow-host staging.test") {
		t.Errorf("not interactive: %+v", r)
	}
	r = runEnv(t, env, t.TempDir(), nil, "webhook", "replay", "str", "--to", "http://meta.test", "--allow-host", "meta.test")
	if r.code != exitRefused || !strings.Contains(r.stderr, "blocked") {
		t.Errorf("blocked: %+v", r)
	}
	env.Interactive, env.Stdin = true, strings.NewReader("\n")
	r = runEnv(t, env, t.TempDir(), nil, "webhook", "replay", "str", "--to", "http://staging.test:1")
	if r.code != exitRefused || !strings.Contains(r.stderr, "10.0.0.1") || !strings.Contains(r.stderr, "looks like a secret") || strings.Contains(r.stderr, "hunter2") {
		t.Errorf("answered no: %+v", r)
	}
	if h := runEnv(t, env, t.TempDir(), nil, "webhook", "history", "str"); !strings.Contains(h.stdout, "has not been replayed") {
		t.Errorf("something was sent: %+v", h)
	}
}

// listenOnNetwork listens on this machine's own network address, which counts
// as another machine.
func listenOnNetwork(t *testing.T) (l net.Listener, own string) {
	t.Helper()
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && !p.Addr().IsLoopback() && !p.Addr().IsLinkLocalUnicast() {
			own = p.Addr().String()
			break
		}
	}
	l, err := net.Listen("tcp", net.JoinHostPort(own, "0"))
	if own == "" || err != nil {
		t.Skip("this machine has no usable network address")
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, own
}

func TestApprovedReplay(t *testing.T) {
	l, own := listenOnNetwork(t)
	var header http.Header
	srv := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { header = r.Header })}
	go func() { _ = srv.Serve(l) }()
	defer srv.Close()

	req := sendable()
	req.Header.Set("Authorization", "Bearer hunter2")
	env := seed(t, req)
	to := "http://" + l.Addr().String()
	r := runEnv(t, env, t.TempDir(), nil, "webhook", "replay", "str", "--to", to, "--allow-host", own)
	if r.code != exitOK || header.Get("Authorization") != "" || !strings.Contains(r.stderr, "Authorization") {
		t.Errorf("got %+v; received %v", r, header)
	}
	env.Interactive, env.Stdin = true, strings.NewReader("y\n")
	r = runEnv(t, env, t.TempDir(), nil, "webhook", "replay", "str", "--to", to, "--send-credentials")
	if r.code != exitOK || header.Get("Authorization") != "Bearer hunter2" {
		t.Errorf("got %+v; received %v", r, header)
	}
}

func TestReplayInvalidUsage(t *testing.T) {
	env := seed(t, stripe())
	for _, args := range [][]string{
		{"replay"}, {"replay", "str"}, {"replay", "str", "--to", "localhost:80"}, {"replay", "str", "--to", "http://a:hunter2@localhost"},
		{"replay", "str", "--to", "http://localhost", "--header", "hunter2"}, {"replay", "str", "--to", "http://localhost", "--header", "X: hunter2\r\nY: 1"},
		{"replay", "str", "--to", "http://localhost", "--header", "Content-Length: 1"}, {"replay", "str", "--to", "http://localhost", "--remove-header", "a b"},
		{"replay", "str", "--to", "http://localhost", "--allow-host", "http://x"}, {"replay", "str", "--to", "http://localhost", "--timeout", "0s"},
		{"replay", "str", "--to", "http://localhost", "--resign", "x"},
		{"history"}, {"export"}, {"export", "str", "--format", "har"}, {"export", "str", "--json", "--format", "curl"},
		{"export", "str", "--json", "--to", "http://x"}, {"export", "str", "--output="},
	} {
		r := runEnv(t, env, t.TempDir(), nil, append([]string{"webhook"}, args...)...)
		if r.code != exitUsage || strings.Contains(r.stderr, "hunter2") {
			t.Errorf("%q: got %+v", args, r)
		}
	}
	for _, name := range []string{"replay", "history", "export"} {
		args := []string{"webhook", name, "zzz"}
		if name == "replay" {
			args = append(args, "--to", "http://localhost")
		}
		if r := runEnv(t, env, t.TempDir(), nil, args...); r.code != exitMissing {
			t.Errorf("%s: got %+v", name, r)
		}
	}
}

func TestExportHidesSecrets(t *testing.T) {
	env := seed(t, stripe())
	for _, format := range []string{"curl", "json"} {
		r := runEnv(t, env, t.TempDir(), nil, "webhook", "export", "str", "--format", format)
		if r.code != exitOK || strings.Contains(r.stdout, "hunter2") || !strings.Contains(r.stdout, "[redacted]") || !strings.Contains(r.stderr, "body was not checked") {
			t.Errorf("%s: got %+v", format, r)
		}
		r = runEnv(t, env, t.TempDir(), nil, "webhook", "export", "str", "--format", format, "--include-secrets")
		if strings.Count(r.stdout, "hunter2") != 2 || !strings.Contains(r.stderr, "original credentials") {
			t.Errorf("%s with secrets: got %+v", format, r)
		}
	}
	r := runEnv(t, env, t.TempDir(), nil, "webhook", "export", "str")
	if !strings.Contains(r.stdout, "--url 'http://127.0.0.1:4780/stripe?") {
		t.Errorf("default URL: %s", r.stdout)
	}
	env.StdoutTerminal = true
	if r := runEnv(t, env, t.TempDir(), nil, "webhook", "export", "str"); r.code != exitRefused || r.stdout != "" {
		t.Errorf("wrote control characters to a terminal: %+v", r)
	}
}

func TestExportToFile(t *testing.T) {
	env := seed(t, github())
	got, srv := receiver(t, 200)
	if r := runEnv(t, env, t.TempDir(), nil, "webhook", "export", "git"); r.code != exitUsage || !strings.Contains(r.stderr, "--output") {
		t.Errorf("binary body: %+v", r)
	}
	path := filepath.Join(t.TempDir(), "it's a script.sh")
	args := []string{"webhook", "export", "git", "--to", srv.URL, "--output", path}
	if r := runEnv(t, env, t.TempDir(), nil, args...); r.code != exitOK || r.stdout != "" {
		t.Fatalf("got %+v", r)
	}
	if _, err := exec.LookPath("curl"); err == nil && runtime.GOOS != "windows" {
		out, err := exec.Command("sh", path).CombinedOutput()
		srv.Close() // wait for the handler before looking at what it received
		if err != nil || len(*got) != 1 || (*got)[0].body != string(github().Body) {
			t.Errorf("running it: %v, %s, received %+v", err, out, *got)
		}
	}
	// Existing files stay as they are, and nothing is left half done.
	if err := errors.Join(os.Remove(path+".body"), os.WriteFile(path, []byte("mine"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if r := runEnv(t, env, t.TempDir(), nil, args...); r.code != exitUsage || !strings.Contains(r.stderr, "already exists") {
		t.Errorf("got %+v", r)
	}
	left, _ := os.ReadFile(path)
	if _, err := os.Stat(path + ".body"); string(left) != "mine" || err == nil {
		t.Errorf("file is now %q; body file: %v", left, err)
	}
}

func TestConfigShowReplay(t *testing.T) {
	config := writeConfig(t, "replay: {default_destination: 'http://localhost/?token=hunter2'}\nsignatures: {s: {scheme: github, secret_env: GH}}\n")
	r := run(t, config, map[string]string{"GH": "hunter2"}, "config", "show")
	if r.code != exitOK || strings.Contains(r.stdout, "hunter2") || !strings.Contains(r.stdout, "signatures.s.secret_env = GH") {
		t.Errorf("got %+v", r)
	}
}
