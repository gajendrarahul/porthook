package cli

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/ports"
	"github.com/gajendrarahul/porthook/internal/view"
	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/store"
)

const helperEnv = "PORTHOOK_TEST_LISTEN"

// TestMain lets the test binary act as a listener that tests can kill.
func TestMain(m *testing.M) {
	ports.ElevatedHow = "with sudo" // expected output is the same on every system
	dir := os.Getenv(helperEnv)
	if dir == "" {
		os.Exit(m.Run())
	}
	same := func() (string, error) { return dir, nil }
	os.Exit(Run(context.Background(), []string{"webhook", "listen", "--port", "0"}, Env{
		Stdout: os.Stdout, Stderr: os.Stderr, UserConfigDir: same, UserDataDir: same,
		LookupEnv: func(string) (string, bool) { return "", false },
	}))
}

// seed returns an Env with stored requests.
func seed(t *testing.T, rs ...webhook.Request) Env {
	t.Helper()
	dir := t.TempDir()
	env := Env{UserDataDir: func() (string, error) { return dir, nil }}
	s, err := store.Create(t.Context(), filepath.Join(dir, "porthook", "webhooks.db"), store.Retention{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, r := range rs {
		if err := s.Record(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func stripe() webhook.Request {
	body := []byte(`{"id":"evt_1","n":1.0,"note":"` + "\u202e" + `"}`)
	return webhook.Request{
		Summary: webhook.Summary{
			ID: "stripe234567", ReceivedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Method: "POST", Host: "localhost:4780",
			Target: "/stripe?token=hunter2&a=1", ContentType: "application/json", Size: int64(len(body)),
		},
		Proto: "HTTP/1.1", RemoteAddr: "127.0.0.1:5", DroppedHeaders: []string{"Cookie"}, Body: body,
		Header: http.Header{"Content-Type": {"application/json"}, "Stripe-Signature": {"t=1,v1=hunter2"}, "X-Evil": {"\x1b[2J"}},
	}
}

func github() webhook.Request {
	return webhook.Request{
		Summary: webhook.Summary{ID: "github234567", ReceivedAt: time.Now(), Method: "PUT", Target: "/github", Size: 3},
		Header:  http.Header{}, Body: []byte("\x00\x1b\xff"),
	}
}

func TestWebhookList(t *testing.T) {
	env := seed(t, stripe(), github())
	got := runEnv(t, env, t.TempDir(), nil, "webhook", "list")
	if got.code != exitOK || strings.Index(got.stdout, "github234567") > strings.Index(got.stdout, "stripe234567") ||
		!strings.Contains(got.stdout, "/stripe?token=[redacted]&a=1") || strings.Contains(got.stdout, "hunter2") {
		t.Errorf("got %+v", got)
	}
	for _, tt := range []struct {
		args      []string
		want, not string
	}{
		{[]string{"--method", "put"}, "github", "stripe"},
		{[]string{"--path", "/str"}, "stripe", "github"},
		{[]string{"--search", "evt_1"}, "stripe", "github"},
		{[]string{"--since", "1d"}, "github", "stripe"},
		{[]string{"--limit", "1"}, "newest 1", "stripe"},
		{[]string{"--search", "zzz"}, "No captured requests match", "github"},
	} {
		got := runEnv(t, env, t.TempDir(), nil, append([]string{"webhook", "list"}, tt.args...)...)
		if got.code != exitOK || !strings.Contains(got.stdout, tt.want) || strings.Contains(got.stdout, tt.not) {
			t.Errorf("%v: got %+v", tt.args, got)
		}
	}
	golden(t, "webhook_list.json", runEnv(t, env, t.TempDir(), nil, "webhook", "list", "--path", "stripe", "--json").stdout)
}

func TestWebhookInspect(t *testing.T) {
	env := seed(t, stripe(), github())
	got := runEnv(t, env, t.TempDir(), nil, "webhook", "inspect", "str")
	for _, want := range []string{`  "id": "evt_1"`, `  "n": 1.0`, "Stripe-Signature: [redacted]", "Cookie: (not stored)", `X-Evil: \x1b[2J`, `\u{202e}`} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("missing %q in:\n%s", want, got.stdout)
		}
	}
	if strings.ContainsAny(got.stdout, "\x1b\u202e") || strings.Contains(got.stdout, "hunter2") {
		t.Errorf("unsafe output: %q", got.stdout)
	}
	if got := runEnv(t, env, t.TempDir(), nil, "webhook", "inspect", "str", "--show-secrets"); strings.Count(got.stdout, "hunter2") != 2 {
		t.Errorf("secrets not shown: %s", got.stdout)
	}
	hidden := writeConfig(t, "webhook:\n  redact_headers: [x-evil]\n")
	if got := runEnv(t, env, hidden, nil, "webhook", "inspect", "str"); !strings.Contains(got.stdout, "X-Evil: [redacted]") {
		t.Errorf("configured header is visible: %s", got.stdout)
	}
	golden(t, "webhook_inspect.json", runEnv(t, env, t.TempDir(), nil, "webhook", "inspect", "str", "--json").stdout)
	if got := runEnv(t, env, t.TempDir(), nil, "webhook", "inspect", "git"); !strings.Contains(got.stdout, "binary or compressed") {
		t.Errorf("got %+v", got)
	}
}

func TestWebhookInspectRaw(t *testing.T) {
	env := seed(t, stripe(), github())
	if got := runEnv(t, env, t.TempDir(), nil, "webhook", "inspect", "git", "--raw"); got.stdout != "\x00\x1b\xff" {
		t.Errorf("got %q", got.stdout)
	}
	env.StdoutTerminal = true
	if got := runEnv(t, env, t.TempDir(), nil, "webhook", "inspect", "git", "--raw"); got.code != exitRefused || got.stdout != "" {
		t.Errorf("terminal: got %+v", got)
	}
}

func TestLongBodyIsCut(t *testing.T) {
	r := github()
	r.Body = []byte(strings.Repeat("é", view.MaxBody))
	got := runEnv(t, seed(t, r), t.TempDir(), nil, "webhook", "inspect", "g")
	if len(got.stdout) > view.MaxBody+1000 || !strings.Contains(got.stdout, "cut here") || strings.Contains(got.stdout, `\x`) {
		t.Errorf("got %d bytes", len(got.stdout))
	}
}

func TestWebhookDelete(t *testing.T) {
	env := seed(t, stripe(), github())
	del := func(answer string, args ...string) result {
		env.Interactive, env.Stdin = answer != "", strings.NewReader(answer)
		return runEnv(t, env, t.TempDir(), nil, append([]string{"webhook"}, args...)...)
	}
	if got := del("", "delete", "str"); got.code != exitRefused {
		t.Errorf("without confirmation: %+v", got)
	}
	if got := del("n\n", "delete", "str"); got.code != exitRefused || !strings.Contains(got.stderr, "stripe234567") {
		t.Errorf("answered no: %+v", got)
	}
	if got := del("", "delete", "str", "nope", "--yes"); got.code != exitMissing {
		t.Errorf("one unknown ID: %+v", got)
	}
	if got := del("y\n", "delete", "str", "stripe"); got.code != exitOK || got.stdout != "Deleted 1 request.\n" {
		t.Errorf("answered yes: %+v", got)
	}
	if got := del("", "purge", "--older-than", "1d", "--yes"); got.stdout != "Deleted 0 requests.\n" {
		t.Errorf("nothing old: %+v", got)
	}
	if got := del("n\n", "purge", "--all"); got.code != exitRefused || !strings.Contains(got.stderr, "Delete 1 request?") {
		t.Errorf("purge answered no: %+v", got)
	}
	if got := del("", "purge", "--all", "--yes", "--json"); got.code != exitOK || !strings.Contains(got.stdout, `"deleted": 1`) {
		t.Errorf("purge: %+v", got)
	}
}

func TestWebhookWithoutDatabase(t *testing.T) {
	dir := t.TempDir()
	env := Env{UserDataDir: func() (string, error) { return dir, nil }}
	for _, tt := range []struct {
		args []string
		code int
	}{
		{[]string{"list"}, exitOK}, {[]string{"purge", "--all"}, exitOK},
		{[]string{"inspect", "a"}, exitMissing}, {[]string{"delete", "a", "--yes"}, exitMissing},
	} {
		if got := runEnv(t, env, t.TempDir(), nil, append([]string{"webhook"}, tt.args...)...); got.code != tt.code {
			t.Errorf("%v: got %+v", tt.args, got)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("reading created files")
	}
}

func TestWebhookInvalidUsage(t *testing.T) {
	env := seed(t)
	for _, args := range []string{
		"list --limit 0", "list --since soon", "inspect", "inspect a b", "inspect a --raw --json", "delete",
		"purge", "purge --all --older-than 1d", "purge --older-than x", "listen --port 70000", "listen --status 99",
		"listen --max-body 5", "listen --host=",
	} {
		if got := runEnv(t, env, t.TempDir(), nil, append([]string{"webhook"}, strings.Fields(args)...)...); got.code != exitUsage {
			t.Errorf("%s: got %+v", args, got)
		}
	}
}

func TestListenRefusesRemoteAddresses(t *testing.T) {
	for _, host := range []string{"0.0.0.0", "::", "192.0.2.1", "::ffff:192.0.2.1"} {
		got := runEnv(t, seed(t), t.TempDir(), nil, "webhook", "listen", "--host", host, "--port", "0", "--json")
		if got.code != exitRefused || !strings.Contains(got.stderr, "remote_not_allowed") {
			t.Errorf("%s: got %+v", host, got)
		}
	}
}

func TestListenOnBusyPort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	got := runEnv(t, seed(t), t.TempDir(), nil, "webhook", "listen", "--port", port)
	if got.code != exitFailure || !strings.Contains(got.stderr, "porthook ports inspect "+port) {
		t.Errorf("got %+v", got)
	}
}

// startListener runs "webhook listen" and returns its URL and a function that
// stops it and returns what it printed.
func startListener(t *testing.T, env Env, args ...string) (url string, stop func() (code int, stdout string)) {
	t.Helper()
	return startListenerLogging(t, env, io.Discard, args...)
}

// startListenerLogging also copies what is written to stderr after the first
// line. It is complete once stop has returned.
func startListenerLogging(t *testing.T, env Env, log io.Writer, args ...string) (url string, stop func() (code int, stdout string)) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	errR, errW := io.Pipe()
	var out strings.Builder
	config := t.TempDir()
	env.Stdout, env.Stderr = &out, errW
	env.LookupEnv = func(string) (string, bool) { return "", false }
	env.UserConfigDir = func() (string, error) { return config, nil }
	code := make(chan int, 1)
	go func() {
		c := Run(ctx, append([]string{"webhook", "listen", "--port", "0"}, args...), env)
		_ = errW.Close()
		code <- c
	}()
	url = readURL(t, errR)
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(log, errR)
	}()
	return url, func() (int, string) {
		cancel()
		c := <-code
		<-copied
		return c, out.String()
	}
}

func readURL(t *testing.T, r io.Reader) string {
	t.Helper()
	lines := bufio.NewReader(r)
	for {
		line, err := lines.ReadString('\n')
		if _, rest, ok := strings.Cut(line, "Listening on "); ok {
			return strings.Fields(rest)[0]
		}
		if err != nil || !strings.HasPrefix(line, "time=") { // debug logs come first
			t.Fatalf("got %q, %v", line, err)
		}
	}
}

func TestListenCapturesAndReports(t *testing.T) {
	env := seed(t)
	url, stop := startListener(t, env, "--json", "--status", "204", "--host", "localhost")
	if !strings.HasPrefix(url, "http://127.0.0.1:") && !strings.HasPrefix(url, "http://[::1]:") {
		t.Errorf("listening on %s", url)
	}
	resp, err := http.Post(url+"/a?key=hunter2", "text/plain", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	// Another process can read while the listener runs.
	listed := runEnv(t, env, t.TempDir(), nil, "webhook", "list", "--json")
	code, out := stop()
	if resp.StatusCode != 204 || code != exitOK || strings.Contains(out+listed.stdout, "hunter2") {
		t.Errorf("status %d, code %d, output %s", resp.StatusCode, code, out)
	}
	var event struct {
		Kind string
		Data struct{ ID, Target string }
	}
	if err := json.Unmarshal([]byte(out), &event); err != nil || event.Kind != "webhook.captured" || !strings.Contains(listed.stdout, event.Data.ID) {
		t.Errorf("event %+v, %v; list %s", event, err, listed.stdout)
	}
	inspect := runEnv(t, env, t.TempDir(), nil, "webhook", "inspect", event.Data.ID, "--json")
	if !strings.Contains(inspect.stdout, base64.StdEncoding.EncodeToString([]byte("hello"))) {
		t.Errorf("got %+v", inspect)
	}
}

// A sender does not repeat a webhook once it has been told 200, so the request
// must survive the listener being killed straight afterwards.
func TestAcknowledgedRequestSurvivesKill(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses Unix paths and signals")
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperEnv+"="+dir)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	resp, err := http.Post(readURL(t, stderr)+"/last", "text/plain", strings.NewReader("precious"))
	if err != nil || resp.StatusCode != 200 {
		t.Fatal(resp, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	env := Env{UserDataDir: func() (string, error) { return dir, nil }}
	if got := runEnv(t, env, t.TempDir(), nil, "webhook", "list", "--search", "precious"); !strings.Contains(got.stdout, "/last") {
		t.Errorf("request lost: %+v", got)
	}
}
