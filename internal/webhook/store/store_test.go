package store

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook"
)

func create(t *testing.T, r Retention) (*Store, string) {
	t.Helper()
	dir := "with space&#%"
	if runtime.GOOS != "windows" { // which forbids it in names
		dir += "?"
	}
	path := filepath.Join(t.TempDir(), dir, "webhooks.db")
	s, err := Create(t.Context(), path, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

func request(id string, age time.Duration, body string) webhook.Request {
	return webhook.Request{
		Summary: webhook.Summary{
			ID: id, ReceivedAt: time.Now().Add(-age).Round(0), Method: "POST", Host: "localhost:4780",
			Target: "/hook?x=%2F1", ContentType: "application/json", Size: int64(len(body)),
		},
		Proto: "HTTP/1.1", RemoteAddr: "127.0.0.1:5", Header: http.Header{"X-A": {"1", "<2>"}},
		DroppedHeaders: []string{"Cookie"}, Body: []byte(body),
	}
}

func record(t *testing.T, s *Store, rs ...webhook.Request) {
	t.Helper()
	for _, r := range rs {
		if err := s.Record(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
}

func ids(t *testing.T, s *Store, f Filter) string {
	t.Helper()
	list, err := s.List(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range list {
		out = append(out, r.ID)
	}
	return strings.Join(out, " ")
}

func TestRoundTrip(t *testing.T) {
	s, path := create(t, Retention{})
	want := request("aaaa", 0, "")
	want.Body = make([]byte, 100_000)
	_, _ = rand.Read(want.Body)
	want.Size = int64(len(want.Body))
	record(t, s, want, request("bbbb", 0, ""))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Get(t.Context(), "AA")
	if err != nil {
		t.Fatal(err)
	}
	if !got.ReceivedAt.Equal(want.ReceivedAt) {
		t.Errorf("time = %v, want %v", got.ReceivedAt, want.ReceivedAt)
	}
	got.ReceivedAt = want.ReceivedAt
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got.Summary)
	}
}

func TestResolve(t *testing.T) {
	s, _ := create(t, Retention{})
	record(t, s, request("abc1", 0, ""), request("abd2", 0, ""))
	for prefix, want := range map[string]error{"abc": nil, "ab": webhook.ErrAmbiguous, "x": webhook.ErrNotFound, "": webhook.ErrNotFound, "%": webhook.ErrNotFound} {
		if _, err := s.Resolve(t.Context(), prefix); !errors.Is(err, want) {
			t.Errorf("%q: got %v, want %v", prefix, err, want)
		}
	}
}

func TestListFilters(t *testing.T) {
	s, _ := create(t, Retention{})
	get := request("get1", time.Hour, "")
	get.Method, get.Target = "GET", "/health"
	bin := request("bin1", time.Minute, "\x00\xffneedle\x00")
	quoted := request("quo1", 2*time.Minute, "")
	quoted.Header = http.Header{"X-Q": {`say "hi" <b>`}}
	record(t, s, get, bin, quoted)
	for _, tt := range []struct {
		f    Filter
		want string
	}{
		{Filter{}, "bin1 quo1 get1"},
		{Filter{Limit: 1}, "bin1"},
		{Filter{Method: "get"}, "get1"},
		{Filter{Path: "/heal"}, "get1"},
		{Filter{Since: time.Now().Add(-10 * time.Minute)}, "bin1 quo1"},
		{Filter{Search: "needle"}, "bin1"},
		{Filter{Search: "\xffneedle"}, "bin1"},
		{Filter{Search: `"hi" <b>`}, "quo1"},
		{Filter{Search: "health"}, "get1"},
		{Filter{Search: "' OR 1=1 --"}, ""},
		{Filter{Method: "GET", Search: "needle"}, ""},
	} {
		if got := ids(t, s, tt.f); got != tt.want {
			t.Errorf("%+v: got %q, want %q", tt.f, got, tt.want)
		}
	}
}

func TestRetention(t *testing.T) {
	old := []webhook.Request{request("r4", 4*time.Hour, "12345"), request("r3", 3*time.Hour, "12345"), request("r2", 2*time.Hour, "12345")}
	for _, tt := range []struct {
		name string
		r    Retention
		want string
	}{
		{"none", Retention{}, "new r2 r3 r4"},
		{"age", Retention{MaxAge: 150 * time.Minute}, "new r2"},
		{"count", Retention{MaxRequests: 3}, "new r2 r3"},
		{"size", Retention{MaxTotalSize: 12}, "new r2"},
		{"keeps the newest whatever its size", Retention{MaxTotalSize: 1}, "new"},
	} {
		s, path := create(t, Retention{})
		record(t, s, old...)
		limited, err := Create(t.Context(), path, tt.r)
		if err != nil {
			t.Fatal(err)
		}
		record(t, limited, request("new", 0, "12345"))
		if got := ids(t, s, Filter{}); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
		_ = limited.Close()
	}
}

func TestExpireAtStart(t *testing.T) {
	s, _ := create(t, Retention{})
	record(t, s, request("old", 2*time.Hour, ""), request("new", 0, ""))
	s.retention.MaxAge = time.Hour
	if err := s.Expire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := ids(t, s, Filter{}); got != "new" {
		t.Errorf("got %q", got)
	}
}

func TestRequestsAreImmutable(t *testing.T) {
	s, _ := create(t, Retention{})
	record(t, s, request("a", 0, "x"))
	if _, err := s.db.ExecContext(t.Context(), "UPDATE requests SET body = x'00'"); err == nil || !strings.Contains(err.Error(), "cannot be changed") {
		t.Errorf("got %v", err)
	}
	if err := s.Record(t.Context(), request("a", 0, "y")); err == nil {
		t.Error("an existing ID was reused")
	}
}

func TestDeleteAndPurgeLeaveNoTrace(t *testing.T) {
	s, path := create(t, Retention{})
	record(t, s, request("a1", 3*time.Hour, "SECRET-ONE"), request("b1", 2*time.Hour, "SECRET-TWO"), request("c1", 0, "SECRET-THREE"))
	onDisk := func(text string) bool {
		t.Helper()
		files, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*"))
		if err != nil || len(files) == 0 {
			t.Fatal(files, err)
		}
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(data, []byte(text)) {
				return true
			}
		}
		return false
	}
	if !onDisk("SECRET-ONE") {
		t.Fatal("the test cannot see stored data")
	}
	if n, err := s.Delete(t.Context(), []string{"a1", "zz"}); n != 1 || err != nil {
		t.Errorf("Delete = %d, %v", n, err)
	}
	if onDisk("SECRET-ONE") {
		t.Error("deleted data is still on disk")
	}
	before := time.Now().Add(-time.Hour)
	if n, err := s.Count(t.Context(), before); n != 1 || err != nil {
		t.Errorf("Count = %d, %v", n, err)
	}
	if n, err := s.Purge(t.Context(), before); n != 1 || err != nil {
		t.Errorf("Purge = %d, %v", n, err)
	}
	if n, err := s.Purge(t.Context(), time.Time{}); n != 1 || err != nil {
		t.Errorf("Purge all = %d, %v", n, err)
	}
	if onDisk("SECRET") {
		t.Error("purged data is still on disk")
	}
}

func TestPrivateFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses the profile's access rules")
	}
	path := filepath.Join(t.TempDir(), "d", "w.db")
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil { // loose from the start
		t.Fatal(err)
	}
	s, err := Create(t.Context(), path, Retention{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	record(t, s, request("a", 0, "x"))
	for name, want := range map[string]os.FileMode{filepath.Dir(path): 0o700, path: 0o600, path + "-wal": 0o600, path + "-shm": 0o600} {
		info, err := os.Stat(name)
		if err != nil {
			t.Error(err)
		} else if got := info.Mode().Perm(); got != want {
			t.Errorf("%s has mode %o, want %o", name, got, want)
		}
	}
}

func TestURIPath(t *testing.T) {
	for in, want := range map[string]string{"/home/me/w.db": "/home/me/w.db", "C:/Users/me/w.db": "/C:/Users/me/w.db"} {
		if got := uriPath(in); got != want {
			t.Errorf("uriPath(%s) = %s", in, got)
		}
	}
}

// The name of a user's directory may contain characters that mean something in
// a URI.
func TestUnusualDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a b%20#é&=", "w.db")
	s, err := Create(t.Context(), path, Retention{})
	if err != nil {
		t.Fatal(err)
	}
	record(t, s, request("a", 0, "x"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error(err)
	}
}

func TestOpenDoesNotCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	if _, err := Open(t.Context(), path); !errors.Is(err, ErrNoDatabase) {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a file was created")
	}
}

func TestNewerDatabaseIsLeftAlone(t *testing.T) {
	s, path := create(t, Retention{})
	if _, err := s.db.ExecContext(t.Context(), "PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), path); !errors.Is(err, ErrNewer) {
		t.Errorf("got %v", err)
	}
}

func TestDamagedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	if err := os.WriteFile(path, []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), path); err == nil {
		t.Error("expected an error")
	}
}

func TestConcurrentStores(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	var wg sync.WaitGroup
	for n := range 4 { // each acts as a separate process, all creating at once
		wg.Go(func() {
			s, err := Create(t.Context(), path, Retention{MaxRequests: 1000})
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			for i := range 10 {
				if err := s.Record(t.Context(), request(fmt.Sprintf("%d-%d", n, i), 0, "x")); err != nil {
					t.Error(err)
				}
				if _, err := s.List(t.Context(), Filter{}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n, err := s.Count(t.Context(), time.Time{}); n != 40 || err != nil {
		t.Errorf("Count = %d, %v", n, err)
	}
}

func BenchmarkRecordWhenFull(b *testing.B) {
	s, err := Create(b.Context(), filepath.Join(b.TempDir(), "w.db"), Retention{time.Hour, 1000, 256 << 20})
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	body := strings.Repeat("x", 4096)
	for i := range 1000 {
		if err := s.Record(b.Context(), request(fmt.Sprint("seed", i), 0, body)); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		if err := s.Record(b.Context(), request(webhook.NewID(), 0, body)); err != nil {
			b.Fatal(err)
		}
	}
}
