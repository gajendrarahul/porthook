package export

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
	"github.com/gajendrarahul/porthook/internal/webhook/server"
)

// received is a channel because the requests come from another process.
type received chan webhook.Request

func (c received) Record(_ context.Context, r webhook.Request) error { c <- r; return nil }

// The exported command is run for real and must reproduce the request.
func TestCurlReproducesRequest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shells for Windows rewrite arguments that look like paths")
	}
	for _, tool := range []string{"sh", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	m := make(received, 1)
	srv := httptest.NewServer(server.Handler(server.Options{
		Recorder: m, Log: slog.New(slog.DiscardHandler), Status: 200, MaxBody: 4 << 20, MaxConcurrent: 4,
	}))
	defer srv.Close()
	dir := t.TempDir()
	marker := filepath.Join(dir, "injected")
	hostile := `'; touch ` + marker + `; echo "$(touch ` + marker + ")`touch " + marker + "` \\ %s !! * é"
	binary := make([]byte, 1_500_000)
	_, _ = rand.Read(binary)

	for _, tt := range []struct {
		name, method, target string
		header               http.Header
		body                 []byte
	}{
		{"plain", "POST", "/hook?a=1", http.Header{"Content-Type": {"application/json"}, "User-Agent": {"Stripe/1.0"}, "Accept": {"*/*"}}, []byte(`{"a":1}`)},
		{"hostile", "POST", "/a/../b//c?x[]={1,2}&y='$(id)'", http.Header{"X-Evil": {hostile, "@/etc/passwd"}, "X-Empty": {""}}, []byte(hostile + "\n\r\nlast\n")},
		{"file lookalike", "POST", "/", http.Header{}, []byte("@/etc/hostname")},
		{"empty body", "POST", "/", http.Header{}, nil},
		{"get", "GET", "/x", http.Header{}, nil},
		{"head", "HEAD", "/x", http.Header{}, nil},
		{"get with body", "GET", "/x", http.Header{}, []byte("q")},
		{"custom method", "PURGE", "/x", http.Header{}, nil},
		{"binary", "PUT", "/x", http.Header{"Content-Encoding": {"gzip"}}, binary},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := webhook.Request{Summary: webhook.Summary{Method: tt.method, Target: tt.target}, Header: tt.header, Body: tt.body}
			file := ""
			if NeedsFile(tt.body) {
				if _, err := Curl(r, srv.URL, ""); !errors.Is(err, ErrNeedsFile) {
					t.Errorf("got %v", err)
				}
				file = filepath.Join(dir, "it's a body")
				if err := os.WriteFile(file, tt.body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			command, err := Curl(r, srv.URL+tt.target, file)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "-c", command)
			cmd.Env = append(os.Environ(), "HOME="+dir) // ignore any .curlrc
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s\n%s", err, out, command)
			}
			got := <-m
			if got.Method != tt.method || got.Target != tt.target || !bytes.Equal(got.Body, tt.body) {
				t.Errorf("got %s %s with %d bytes from:\n%.500s", got.Method, got.Target, len(got.Body), command)
			}
			if h := replay.Headers(got.Header); !reflect.DeepEqual(h, tt.header) {
				t.Errorf("headers = %v, want %v", h, tt.header)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the exported command ran injected code")
			}
		})
	}
}

func FuzzQuote(f *testing.F) {
	f.Add("a'b$(x)`y`\\")
	f.Fuzz(func(t *testing.T, s string) {
		if strings.ContainsRune(s, 0) {
			t.Skip()
		}
		out, err := exec.Command("sh", "-c", "printf %s "+quote(s)).Output()
		if err != nil || string(out) != s {
			t.Errorf("quote(%q) became %q, %v", s, out, err)
		}
	})
}
