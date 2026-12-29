package server

import (
	"bufio"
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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/store"
)

type memory struct {
	mu   sync.Mutex
	reqs []webhook.Request
	err  error
	wait chan struct{}
}

func (m *memory) Record(ctx context.Context, r webhook.Request) error {
	if m.wait != nil {
		select {
		case <-m.wait:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err == nil {
		m.reqs = append(m.reqs, r)
	}
	return m.err
}

func (m *memory) all() []webhook.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.reqs)
}

func options(r Recorder) Options {
	return Options{
		Recorder: r, Log: slog.New(slog.DiscardHandler), Status: 200, MaxBody: 1 << 20, MaxConcurrent: 32,
		DropHeaders: []string{"cookie"},
	}
}

func serve(t *testing.T, o Options) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(Handler(o))
	t.Cleanup(srv.Close)
	return srv
}

// raw sends bytes as they are and returns the status line.
func raw(t *testing.T, addr, text string) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := io.WriteString(c, text); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(line)
}

func TestCaptureIsExact(t *testing.T) {
	m := &memory{}
	o := options(m)
	o.Status = http.StatusAccepted
	srv := serve(t, o)
	body := make([]byte, 50_000)
	_, _ = rand.Read(body)
	req, _ := http.NewRequest("PATCH", srv.URL, bytes.NewReader(body))
	req.URL.Opaque = "//" + req.URL.Host + "/a//b/../c%2Fd?x=1&x=%zz&y"
	req.Header = http.Header{"X-Two": {"1", "2"}, "Content-Encoding": {"gzip"}, "Cookie": {"s=1"}, "Content-Type": {"a/b"}}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("status %d", resp.StatusCode)
	}
	got := m.all()[0]
	if !bytes.Equal(got.Body, body) || got.Size != int64(len(body)) {
		t.Error("body was changed")
	}
	if got.Method != "PATCH" || !strings.HasSuffix(got.Target, "/a//b/../c%2Fd?x=1&x=%zz&y") || got.ContentType != "a/b" {
		t.Errorf("got %+v", got.Summary)
	}
	if !slices.Equal(got.Header["X-Two"], []string{"1", "2"}) || got.Header.Get("Content-Encoding") != "gzip" {
		t.Errorf("headers %v", got.Header)
	}
	if _, kept := got.Header["Cookie"]; kept || !slices.Equal(got.DroppedHeaders, []string{"Cookie"}) {
		t.Errorf("cookie kept, or not reported: %v", got.DroppedHeaders)
	}
}

func TestUnusualRequests(t *testing.T) {
	m := &memory{}
	srv := serve(t, options(m))
	addr := srv.Listener.Addr().String()
	for _, text := range []string{
		"OPTIONS /x HTTP/1.1\r\nHost: h\r\nConnection: close\r\n\r\n",
		"PURGE / HTTP/1.0\r\n\r\n",
		"POST /chunked HTTP/1.1\r\nHost: h\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n3\r\nabc\r\n0\r\n\r\n",
	} {
		if got := raw(t, addr, text); !strings.Contains(got, "200") {
			t.Errorf("%q: %s", text, got)
		}
	}
	if got := m.all(); len(got) != 3 || string(got[2].Body) != "abc" {
		t.Errorf("got %d requests", len(got))
	}
	for _, text := range []string{"nonsense\r\n\r\n", "GET / HTTP/1.1\r\nHost: h\r\nBad Header: x\r\n\r\n"} {
		if got := raw(t, addr, text); !strings.Contains(got, "400") {
			t.Errorf("%q: %s", text, got)
		}
	}
}

func TestIncompleteBodyIsNotSaved(t *testing.T) {
	m := &memory{}
	srv := serve(t, options(m))
	c, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(c, "POST / HTTP/1.1\r\nHost: h\r\nContent-Length: 10\r\n\r\nabc")
	_ = c.(*net.TCPConn).CloseWrite()
	line, _ := bufio.NewReader(c).ReadString('\n')
	_ = c.Close()
	if !strings.Contains(line, "400") || len(m.all()) != 0 {
		t.Errorf("answer %q, saved %d", line, len(m.all()))
	}
}

func TestBodyLimit(t *testing.T) {
	m := &memory{}
	o := options(m)
	o.MaxBody = 10
	srv := serve(t, o)
	for _, tt := range []struct {
		body io.Reader
		want int
	}{
		{strings.NewReader("0123456789"), 200},
		{strings.NewReader("0123456789a"), 413},
		{io.MultiReader(strings.NewReader("0123456789a")), 413}, // sent without a length
	} {
		resp, err := http.Post(srv.URL, "text/plain", tt.body)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tt.want {
			t.Errorf("status %d, want %d", resp.StatusCode, tt.want)
		}
	}
	if len(m.all()) != 1 {
		t.Errorf("saved %d requests", len(m.all()))
	}
}

func TestStorageFailureAsksForRetry(t *testing.T) {
	o := options(&memory{err: errors.New("disk full: /secret/path")})
	o.OnCapture = func(webhook.Summary) { t.Error("reported as captured") }
	resp, err := http.Post(serve(t, o).URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" || strings.Contains(string(body), "secret") {
		t.Errorf("got %d %q", resp.StatusCode, body)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	m := &memory{wait: make(chan struct{})}
	o := options(m)
	o.MaxConcurrent = 1
	h := Handler(o).(*handler)
	srv := httptest.NewServer(h)
	defer srv.Close()
	first := make(chan int)
	go func() {
		resp, err := http.Post(srv.URL, "", nil)
		if err != nil {
			first <- 0
			return
		}
		_ = resp.Body.Close()
		first <- resp.StatusCode
	}()
	for len(h.slots) == 0 {
		time.Sleep(time.Millisecond)
	}
	resp, err := http.Post(srv.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("second request: %d", resp.StatusCode)
	}
	close(m.wait)
	if got := <-first; got != 200 {
		t.Errorf("first request: %d", got)
	}
}

func TestSlowReporterDoesNotDelaySender(t *testing.T) {
	release := make(chan struct{})
	o := options(&memory{})
	o.OnCapture = func(webhook.Summary) { <-release }
	srv := serve(t, o)
	defer close(release)
	client := http.Client{Timeout: 5 * time.Second}
	resp, err := client.Post(srv.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

func TestConcurrentSendersWithRealStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	s, err := store.Create(t.Context(), path, store.Retention{MaxRequests: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := serve(t, options(s))
	var wg sync.WaitGroup
	for n := range 20 {
		wg.Go(func() {
			for i := range 5 {
				resp, err := http.Post(srv.URL, "text/plain", strings.NewReader(fmt.Sprint(n, i)))
				if err != nil {
					t.Error(err)
					return
				}
				_ = resp.Body.Close()
				if resp.StatusCode != 200 {
					t.Errorf("status %d", resp.StatusCode)
				}
			}
		})
	}
	wg.Wait()
	if n, err := s.Count(t.Context(), time.Time{}); n != 100 || err != nil {
		t.Errorf("Count = %d, %v", n, err)
	}
}

func TestServeFinishesRequestsInProgress(t *testing.T) {
	m := &memory{wait: make(chan struct{})}
	o := options(m)
	h := Handler(o).(*handler)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- Serve(ctx, l, h, o.Log) }()
	answer := make(chan error, 1)
	go func() {
		resp, err := http.Post("http://"+l.Addr().String(), "", nil)
		if err == nil {
			_ = resp.Body.Close()
		}
		answer <- err
	}()
	for len(h.slots) == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	close(m.wait)
	if err := <-answer; err != nil {
		t.Errorf("sender: %v", err)
	}
	if err := <-served; err != nil {
		t.Errorf("Serve: %v", err)
	}
	if len(m.all()) != 1 {
		t.Error("request lost")
	}
}

// Any web page can send requests to a local listener, but must learn nothing.
func TestWebPageLearnsNothing(t *testing.T) {
	m := &memory{}
	url := serve(t, options(m)).URL
	for _, method := range []string{"POST", "GET", "OPTIONS"} {
		req, err := http.NewRequest(method, url+"/", strings.NewReader("stored earlier"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Access-Control-Request-Method", "POST")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if len(body) != 0 {
			t.Errorf("%s: body %q", method, body)
		}
		for name := range resp.Header {
			if strings.HasPrefix(name, "Access-Control-") {
				t.Errorf("%s: sent %s", method, name)
			}
		}
	}
}
