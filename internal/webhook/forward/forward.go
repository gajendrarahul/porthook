// Package forward sends requests to an application as soon as they have been
// captured.
package forward

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
)

// MaxWaiting is how many requests can wait to be forwarded. Only their IDs are
// kept in memory.
const MaxWaiting = 1000

// Reason says why a request was not forwarded.
type Reason string

// Reasons.
const (
	FromBrowser Reason = "from_browser"
	QueueFull   Reason = "queue_full"
	NotStored   Reason = "not_stored"
	Destination Reason = "destination"
)

var (
	// ErrFromBrowser means that a web page sent the request, which a webhook
	// sender never does.
	ErrFromBrowser = errors.New("it came from a web page")
	// ErrQueueFull means that too many requests were waiting.
	ErrQueueFull = errors.New("too many requests are waiting")
)

// browserHeaders are added by browsers, and pages cannot remove them.
var browserHeaders = []string{"Origin", "Sec-Fetch-Site"}

// Store reads captures and remembers what happened to them.
type Store interface {
	Get(ctx context.Context, id string) (webhook.Request, error)
	RecordAttempt(ctx context.Context, a webhook.Attempt) error
}

// Result is what happened to one request.
type Result struct {
	RequestID string
	// Skipped is empty if the request was sent. Otherwise Err explains it, and
	// Plan and Attempt are empty.
	Skipped Reason
	Err     error
	Plan    replay.Plan
	Attempt webhook.Attempt
	// SaveErr means that the attempt is missing from the history.
	SaveErr error
}

// Options configures a Forwarder.
type Options struct {
	Store           Store
	Replay          replay.Service
	To              string
	SendCredentials bool
	// Grace is how long the current request may continue after a stop.
	Grace time.Duration
	// OnResult is called after each request, never concurrently.
	OnResult func(Result)
}

// Forwarder sends requests one at a time, in the order they were added.
type Forwarder struct {
	Options
	queue chan string
}

// New returns a Forwarder that can hold a number of waiting requests.
func New(o Options, waiting int) *Forwarder {
	return &Forwarder{o, make(chan string, waiting)}
}

// Add queues a captured request without blocking. It returns ErrQueueFull if
// there is no room.
func (f *Forwarder) Add(id string) error {
	select {
	case f.queue <- id:
		return nil
	default:
		return ErrQueueFull
	}
}

// Waiting returns how many requests have not been taken from the queue.
func (f *Forwarder) Waiting() int { return len(f.queue) }

// Run sends queued requests until ctx is cancelled and the current one is
// finished or interrupted.
func (f *Forwarder) Run(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case id := <-f.queue:
			f.OnResult(f.forward(ctx, id))
		}
	}
}

func (f *Forwarder) forward(ctx context.Context, id string) Result {
	ctx, cancel := extend(ctx, f.Grace)
	defer cancel()
	res := Result{RequestID: id}
	skip := func(r Reason, err error) Result {
		res.Skipped, res.Err = r, err
		return res
	}
	r, err := f.Store.Get(ctx, id)
	if err != nil {
		return skip(NotStored, err)
	}
	if fromBrowser(r) {
		return skip(FromBrowser, ErrFromBrowser)
	}
	plan, err := f.Replay.Prepare(ctx, r, replay.Options{To: f.To, SendCredentials: f.SendCredentials})
	if err != nil {
		return skip(Destination, err)
	}
	attempt, err := f.Replay.Send(ctx, plan, false)
	if attempt.ID == "" { // nothing was sent
		return skip(Destination, err)
	}
	res.Plan, res.Attempt = plan, attempt
	// Remember the attempt even if it was interrupted.
	res.SaveErr = f.Store.RecordAttempt(context.WithoutCancel(ctx), attempt)
	return res
}

func fromBrowser(r webhook.Request) bool {
	return slices.ContainsFunc(browserHeaders, func(name string) bool {
		_, ok := r.Header[name]
		return ok || slices.ContainsFunc(r.DroppedHeaders, func(d string) bool { return strings.EqualFold(d, name) })
	})
}

// extend returns a context that is cancelled some time after its parent.
func extend(parent context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	stop := context.AfterFunc(parent, func() {
		t := time.NewTimer(grace)
		defer t.Stop()
		select {
		case <-t.C:
			cancel()
		case <-ctx.Done():
		}
	})
	return ctx, func() { stop(); cancel() }
}
