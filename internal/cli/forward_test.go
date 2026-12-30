package cli

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook/replay"
)

func post(t *testing.T, url, body string, header ...string) {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("the sender got %d", resp.StatusCode)
	}
}

// application answers with the status in the path and announces each request.
func application(t *testing.T) (url string, got chan receivedRequest) {
	t.Helper()
	got = make(chan receivedRequest, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasPrefix(r.URL.Path, "/fail") {
			w.WriteHeader(500)
		}
		got <- receivedRequest{r.RequestURI, r.Header, string(body)}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, got
}

func receive(t *testing.T, got chan receivedRequest) receivedRequest {
	t.Helper()
	select {
	case r := <-got:
		return r
	case <-time.After(20 * time.Second):
		t.Fatal("nothing was forwarded")
		return receivedRequest{}
	}
}

func TestListenForwards(t *testing.T) {
	env := seed(t)
	app, got := application(t)
	var log strings.Builder
	url, stop := startListenerLogging(t, env, &log, "--forward-to", app)
	post(t, url+"/ok?token=hunter2", "one", "Cookie", "hunter2")
	if r := receive(t, got); r.target != "/ok?token=hunter2" || r.body != "one" {
		t.Errorf("received %+v", r)
	}
	post(t, url+"/page", "two", "Origin", "https://evil.example")
	post(t, url+"/fail", "three", "Cookie", "hunter2")
	if r := receive(t, got); r.target != "/fail" {
		t.Errorf("received %+v", r)
	}
	code, out := stop()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != exitOK || len(lines) != 6 || strings.Contains(out+log.String(), "hunter2") {
		t.Fatalf("code %d, output:\n%s\n%s", code, out, log.String())
	}
	position := func(text string) int {
		for i, l := range lines {
			if strings.Contains(l, text) {
				return i
			}
		}
		t.Errorf("missing %q in:\n%s", text, out)
		return -1
	}
	// Every result comes below its capture.
	for _, pair := range [][2]string{{"POST /ok", "-> 200 OK"}, {"POST /page", "not forwarded: it came from a web page"}, {"POST /fail", "-> 500 Internal Server Error"}} {
		capture, result := position(pair[0]), position(pair[1])
		if capture > result || strings.Fields(lines[capture])[1] != strings.Fields(lines[result])[1] {
			t.Errorf("%v do not match in:\n%s", pair, out)
		}
	}
	for _, want := range []string{
		"Forwarding to " + app + "\n", "has no path", "Captured 3 requests. Forwarded 2: 1 accepted, 1 not accepted. Not forwarded: 1.",
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("missing %q in:\n%s", want, log.String())
		}
	}
	if n := strings.Count(log.String(), "not stored"); n != 1 {
		t.Errorf("the warning about Cookie was shown %d times", n)
	}
	id := strings.Fields(lines[position("-> 500")])[1]
	if h := runEnv(t, env, t.TempDir(), nil, "webhook", "history", id); !strings.Contains(h.stdout, "500 Internal Server Error") {
		t.Errorf("history: %+v", h)
	}
}

func TestListenForwardsJSON(t *testing.T) {
	app, got := application(t)
	var log strings.Builder
	url, stop := startListenerLogging(t, seed(t), &log, "--json", "--forward-to", app+"/fixed")
	post(t, url+"/any", "one")
	if r := receive(t, got); r.target != "/fixed" {
		t.Errorf("received %+v", r)
	}
	post(t, url+"/any", "two", "Sec-Fetch-Site", "cross-site")
	post(t, url+"/any", "three")
	receive(t, got) // so the skipped one has been handled too
	_, out := stop()
	kinds := map[string]int{}
	for line := range strings.Lines(out) {
		var event struct {
			Kind string
			Data struct {
				RequestID string `json:"request_id"`
				Reason    string
				Status    int
			}
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("%v in %s", err, line)
		}
		kinds[event.Kind]++
		switch d := event.Data; event.Kind {
		case "webhook.forwarded":
			if d.Status != 200 || d.RequestID == "" {
				t.Errorf("got %s", line)
			}
		case "webhook.forward_skipped":
			if d.Reason != "from_browser" || d.RequestID == "" {
				t.Errorf("got %s", line)
			}
		}
	}
	if kinds["webhook.captured"] != 3 || kinds["webhook.forwarded"] != 2 || kinds["webhook.forward_skipped"] != 1 || strings.Contains(log.String(), "no path") {
		t.Errorf("got %v; %s", kinds, log.String())
	}
}

// The sender must not notice that the application hangs or is not running.
func TestApplicationDoesNotDelaySender(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close() // accepts connections but never answers
	env := seed(t)
	var log strings.Builder
	url, stop := startListenerLogging(t, env, &log, "--forward-to", "http://"+l.Addr().String()+"/")
	start := time.Now()
	for range 5 {
		post(t, url, "x")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the sender waited %s", took)
	}
	_ = l.Close() // resets the connection, so stopping is quick
	if code, _ := stop(); code != exitOK || !strings.Contains(log.String(), "Captured 5 requests. Forwarded ") {
		t.Errorf("code %d: %s", code, log.String())
	}
	if list := runEnv(t, env, t.TempDir(), nil, "webhook", "list", "--json"); strings.Count(list.stdout, `"id"`) != 5 {
		t.Errorf("captures lost: %s", list.stdout)
	}
}

func TestForwardRefusals(t *testing.T) {
	env := seed(t)
	env.Resolver = dns{"staging.test": "10.0.0.1", "meta.test": "169.254.169.254"}
	for _, tt := range []struct {
		args string
		code int
		want string
	}{
		{"--forward-to=", exitUsage, "must not be empty"},
		{"--forward-to localhost:80", exitUsage, "http://"},
		{"--forward-to http://a:hunter2@localhost", exitUsage, "user name"},
		{"--forward-to http://localhost --allow-host http://x", exitUsage, "--allow-host"},
		{"--allow-host x", exitUsage, "needs --forward-to"},
		{"--send-credentials", exitUsage, "needs --forward-to"},
		{"--forward-to http://staging.test", exitRefused, "destination_not_approved"},
		{"--forward-to http://meta.test --allow-host meta.test", exitRefused, "destination_blocked"},
	} {
		r := runEnv(t, env, t.TempDir(), nil, append([]string{"webhook", "listen", "--port", "0", "--json"}, strings.Fields(tt.args)...)...)
		if r.code != tt.code || !strings.Contains(r.stderr, tt.want) || strings.Contains(r.stderr, "hunter2") || strings.Contains(r.stderr, "Listening") {
			t.Errorf("%s: got %+v", tt.args, r)
		}
	}
}

func TestForwardApproval(t *testing.T) {
	for _, tt := range []struct {
		answer string
		code   int
	}{{"y\n", exitOK}, {"\n", exitRefused}, {"yep\n", exitRefused}} {
		var asked strings.Builder
		a := &app{env: Env{Interactive: true, Stdin: strings.NewReader(tt.answer), Stderr: &asked}}
		s := replay.Service{Resolver: dns{"staging.test": "10.0.0.1"}, Timeout: time.Second}
		_, err := a.approveForwarding(t.Context(), &s, &net.TCPAddr{}, forwardFlags{to: "http://staging.test/hook"})
		if code, _ := classify(err); code != tt.code || !strings.Contains(asked.String(), "http://staging.test/hook (10.0.0.1)") {
			t.Errorf("%q: got %v after %q", tt.answer, err, asked.String())
		}
		if approved := len(s.AllowedHosts) == 1; approved != (tt.code == exitOK) {
			t.Errorf("%q: allowed hosts %v", tt.answer, s.AllowedHosts)
		}
	}
}

func TestForwardToListenerIsRefused(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	_ = l.Close()
	env := seed(t)
	env.Resolver = dns{"app.test": "127.0.0.1"}
	for _, host := range []string{"127.0.0.1", "[::ffff:127.0.0.1]", "app.test"} {
		r := runEnv(t, env, t.TempDir(), nil, "webhook", "listen", "--json", "--port", port, "--forward-to", "http://"+host+":"+port+"/x")
		if r.code != exitRefused || !strings.Contains(r.stderr, "forward_loop") {
			t.Errorf("%s: got %+v", host, r)
		}
	}

	any4, any6 := &net.TCPAddr{IP: net.IPv4zero, Port: 80}, &net.TCPAddr{IP: net.IPv6unspecified, Port: 80}
	for _, tt := range []struct {
		listener net.Addr
		dest     string
		want     bool
	}{
		{any4, "127.0.0.1:80", true}, {any6, "[::1]:80", true}, {any6, "127.0.0.1:80", true},
		{any4, "127.0.0.1:81", false}, {any4, "8.8.8.8:80", false},
		{&net.TCPAddr{IP: net.IPv6loopback, Port: 80}, "127.0.0.1:80", false},
	} {
		if got := reachesListener(tt.listener, []netip.AddrPort{netip.MustParseAddrPort(tt.dest)}); got != tt.want {
			t.Errorf("%s to %s: got %v", tt.listener, tt.dest, got)
		}
	}
}

// Sends to this machine's own network address, which counts as another machine.
func TestForwardKeepsCredentialsLocal(t *testing.T) {
	l, own := listenOnNetwork(t)
	got := make(chan receivedRequest, 10)
	srv := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got <- receivedRequest{header: r.Header} })}
	go func() { _ = srv.Serve(l) }()
	defer srv.Close()
	for _, tt := range []struct {
		args []string
		want string
	}{{nil, ""}, {[]string{"--send-credentials"}, "Bearer hunter2"}} {
		url, stop := startListener(t, seed(t), append(tt.args, "--forward-to", "http://"+l.Addr().String()+"/x", "--allow-host", own)...)
		post(t, url, "x", "Authorization", "Bearer hunter2")
		if r := receive(t, got); r.header.Get("Authorization") != tt.want {
			t.Errorf("%v: received %v", tt.args, r.header)
		}
		stop()
	}
}
