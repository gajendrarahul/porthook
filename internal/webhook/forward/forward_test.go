package forward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
)

type memory struct {
	mu       sync.Mutex
	reqs     map[string]webhook.Request
	attempts []webhook.Attempt
}

func (m *memory) Get(_ context.Context, id string) (webhook.Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.reqs[id]
	if !ok {
		return r, webhook.ErrNotFound
	}
	return r, nil
}

func (m *memory) RecordAttempt(ctx context.Context, a webhook.Attempt) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.attempts = append(m.attempts, a)
	return ctx.Err()
}

func stored(rs ...webhook.Request) *memory {
	m := &memory{reqs: map[string]webhook.Request{}}
	for _, r := range rs {
		m.reqs[r.ID] = r
	}
	return m
}

func request(id string) webhook.Request {
	return webhook.Request{
		Summary: webhook.Summary{ID: id, Method: "PUT", Target: "/hook?id=" + id},
		Header:  http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer s3cret"}, "X-Two": {"1", "2"}},
		Body:    []byte("\x00body of " + id),
	}
}

// dns answers each lookup with the next address.
type dns struct{ answers []string }

func (d *dns) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	a := d.answers[0]
	if len(d.answers) > 1 {
		d.answers = d.answers[1:]
	}
	return []netip.Addr{netip.MustParseAddr(a)}, nil
}

// start runs a forwarder. The returned channel gives its results.
func start(t *testing.T, m *memory, o Options) (f *Forwarder, results chan Result, stop func()) {
	t.Helper()
	results = make(chan Result, 100)
	o.Store, o.OnResult = m, func(r Result) { results <- r }
	o.Replay.Now = time.Now
	if o.Replay.Timeout == 0 {
		o.Replay.Timeout = 10 * time.Second
	}
	f = New(o, 100)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.Run(ctx) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return f, results, stop
}

func add(t *testing.T, f *Forwarder, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := f.Add(id); err != nil {
			t.Fatal(err)
		}
	}
}

func next(t *testing.T, results chan Result) Result {
	t.Helper()
	select {
	case r := <-results:
		return r
	case <-time.After(20 * time.Second):
		t.Fatal("no result")
		return Result{}
	}
}

func TestForwardIsFaithfulAndInOrder(t *testing.T) {
	var ids []string
	var rs []webhook.Request
	for i := range 20 {
		ids = append(ids, fmt.Sprint("id", i))
		rs = append(rs, request(ids[i]))
	}
	var active, overlaps atomic.Int32
	var got []string
	app := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if active.Add(1) > 1 {
			overlaps.Add(1)
		}
		defer active.Add(-1)
		body, _ := io.ReadAll(r.Body)
		id := r.URL.Query().Get("id")
		want := request(id)
		if r.Method != "PUT" || r.RequestURI != want.Target || !bytes.Equal(body, want.Body) ||
			!slices.Equal(r.Header["X-Two"], []string{"1", "2"}) || r.Header.Get("Authorization") != "Bearer s3cret" {
			t.Errorf("received %s %s %v %q", r.Method, r.RequestURI, r.Header, body)
		}
		got = append(got, id)
		time.Sleep(time.Millisecond)
	}))
	defer app.Close()
	m := stored(rs...)
	f, results, stop := start(t, m, Options{To: app.URL})
	add(t, f, ids...)
	for _, id := range ids {
		if r := next(t, results); r.RequestID != id || r.Skipped != "" || !r.Attempt.Succeeded() || r.SaveErr != nil {
			t.Errorf("%s: got %+v", id, r)
		}
	}
	stop()
	if !slices.Equal(got, ids) || overlaps.Load() != 0 || len(m.attempts) != len(ids) || f.Waiting() != 0 {
		t.Errorf("order %v, %d overlaps, %d attempts, %d waiting", got, overlaps.Load(), len(m.attempts), f.Waiting())
	}
}

func TestBrowserRequestsAreNotForwarded(t *testing.T) {
	var received atomic.Int32
	app := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { received.Add(1) }))
	defer app.Close()
	origin, site, dropped, gone := request("origin"), request("site"), request("dropped"), "gone"
	origin.Header["Origin"] = []string{"null"}
	site.Header["Sec-Fetch-Site"] = []string{"cross-site"}
	dropped.DroppedHeaders = []string{"Origin"}
	f, results, _ := start(t, stored(origin, site, dropped), Options{To: app.URL})
	add(t, f, "origin", "site", "dropped", gone)
	for range 3 {
		if r := next(t, results); r.Skipped != FromBrowser || !errors.Is(r.Err, ErrFromBrowser) {
			t.Errorf("got %+v", r)
		}
	}
	if r := next(t, results); r.Skipped != NotStored || r.RequestID != gone {
		t.Errorf("deleted capture: %+v", r)
	}
	if received.Load() != 0 {
		t.Error("something was sent")
	}
}

func TestDestinationIsCheckedForEachRequest(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer app.Close()
	u, _ := url.Parse(app.URL)
	d := &dns{[]string{"127.0.0.1", "8.8.8.8", "169.254.169.254"}}
	m := stored(request("a"), request("b"), request("c"))
	f, results, _ := start(t, m, Options{To: "http://app.test:" + u.Port(), Replay: replay.Service{Resolver: d}})
	add(t, f, "a", "b", "c")
	if r := next(t, results); !r.Attempt.Succeeded() {
		t.Errorf("local: %+v", r)
	}
	if r := next(t, results); r.Skipped != Destination || !errors.Is(r.Err, replay.ErrNotApproved) {
		t.Errorf("another machine: %+v", r)
	}
	if r := next(t, results); r.Skipped != Destination || !errors.Is(r.Err, replay.ErrBlocked) {
		t.Errorf("metadata: %+v", r)
	}
	if len(m.attempts) != 1 {
		t.Errorf("%d attempts", len(m.attempts))
	}
}

func TestForwardDoesNotFollowRedirects(t *testing.T) {
	var followed atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Store(true) }))
	defer other.Close()
	app := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer app.Close()
	f, results, _ := start(t, stored(request("a")), Options{To: app.URL})
	add(t, f, "a")
	if r := next(t, results); r.Attempt.Status != http.StatusTemporaryRedirect || followed.Load() {
		t.Errorf("got %+v", r)
	}
}

func TestQueueIsBounded(t *testing.T) {
	f := New(Options{}, 2)
	add(t, f, "a", "b")
	if err := f.Add("c"); !errors.Is(err, ErrQueueFull) || f.Waiting() != 2 {
		t.Errorf("got %v, %d waiting", err, f.Waiting())
	}
}

// hanging is an application that answers only when released.
func hanging(t *testing.T) (url string, reached, release chan struct{}) {
	t.Helper()
	reached, release = make(chan struct{}, 10), make(chan struct{})
	app := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // or a lost connection goes unnoticed
		reached <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(app.Close)
	return app.URL, reached, release
}

func TestStopInterruptsAfterGrace(t *testing.T) {
	to, reached, _ := hanging(t)
	m := stored(request("a"), request("b"))
	f, results, stop := start(t, m, Options{To: to, Grace: 20 * time.Millisecond})
	add(t, f, "a", "b")
	<-reached
	stop()
	if r := next(t, results); !strings.Contains(r.Attempt.Error, "interrupted") || r.SaveErr != nil {
		t.Errorf("got %+v", r)
	}
	if len(m.attempts) != 1 || f.Waiting() != 1 {
		t.Errorf("%d attempts, %d waiting", len(m.attempts), f.Waiting())
	}
}

func TestStopLetsCurrentRequestFinish(t *testing.T) {
	to, reached, release := hanging(t)
	f, results, stop := start(t, stored(request("a")), Options{To: to, Grace: time.Minute})
	add(t, f, "a")
	<-reached
	time.AfterFunc(20*time.Millisecond, func() { close(release) })
	stop()
	if r := next(t, results); !r.Attempt.Succeeded() {
		t.Errorf("got %+v", r)
	}
}
