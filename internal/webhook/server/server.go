// Package server captures incoming HTTP requests.
package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook"
)

const (
	headerTimeout = 5 * time.Second
	readTimeout   = 30 * time.Second
	// writeTimeout counts from the end of the headers, so it also covers
	// reading the body and saving.
	writeTimeout   = readTimeout + saveTimeout + 10*time.Second
	saveTimeout    = 10 * time.Second
	idleTimeout    = 60 * time.Second
	maxHeaderBytes = 64 << 10
	drainTimeout   = 10 * time.Second
)

// Recorder saves requests. When Record returns nil, the request must survive a
// crash, because its sender will not send it again.
type Recorder interface {
	Record(ctx context.Context, r webhook.Request) error
}

// Options configures a capture handler.
type Options struct {
	Recorder      Recorder
	Log           *slog.Logger
	Status        int   // sent for each saved request
	MaxBody       int64 // bytes
	MaxConcurrent int
	DropHeaders   []string // not saved
	// OnCapture is called after the sender has been answered. Calls may be
	// concurrent.
	OnCapture func(webhook.Summary)
}

type handler struct {
	Options
	slots chan struct{}
}

// Handler captures every request it receives. It never returns stored data.
func Handler(o Options) http.Handler {
	return &handler{o, make(chan struct{}, o.MaxConcurrent)}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		h.reject(w, http.StatusServiceUnavailable, "too many requests at once")
		return
	}

	if r.ContentLength > h.MaxBody {
		h.reject(w, http.StatusRequestEntityTooLarge, "request body is too large")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.MaxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			h.reject(w, http.StatusRequestEntityTooLarge, "request body is too large")
		} else {
			h.reject(w, http.StatusBadRequest, "request body could not be read completely")
		}
		return
	}

	header := r.Header.Clone()
	req := webhook.Request{
		Summary: webhook.Summary{
			ID: webhook.NewID(), ReceivedAt: time.Now(), Method: r.Method, Host: r.Host, Target: r.RequestURI,
			ContentType: r.Header.Get("Content-Type"), Size: int64(len(body)),
		},
		Proto: r.Proto, RemoteAddr: r.RemoteAddr,
		DroppedHeaders: webhook.DropHeaders(header, h.DropHeaders), Header: header, Body: body,
	}
	// The whole request has arrived, so save it even if the sender leaves.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), saveTimeout)
	defer cancel()
	if err := h.Recorder.Record(ctx, req); err != nil {
		h.Log.Error("request not saved", "error", err)
		h.reject(w, http.StatusServiceUnavailable, "request could not be saved")
		return
	}

	w.Header().Set("Content-Length", "0")
	w.WriteHeader(h.Status)
	// Answer before reporting, so that a slow terminal does not delay the
	// sender. An error means the sender has gone; the request is safe.
	_ = http.NewResponseController(w).Flush()
	if h.OnCapture != nil {
		h.OnCapture(req.Summary)
	}
}

func (h *handler) reject(w http.ResponseWriter, status int, reason string) {
	h.Log.Warn("request rejected", "status", status, "reason", reason)
	if status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	http.Error(w, reason, status)
}

// Serve accepts connections until ctx is cancelled, then finishes the requests
// in progress.
func Serve(ctx context.Context, l net.Listener, h http.Handler, log *slog.Logger) error {
	srv := &http.Server{
		Handler:                      h,
		ReadHeaderTimeout:            headerTimeout,
		ReadTimeout:                  readTimeout,
		WriteTimeout:                 writeTimeout,
		IdleTimeout:                  idleTimeout,
		MaxHeaderBytes:               maxHeaderBytes,
		DisableGeneralOptionsHandler: true, // capture "OPTIONS *" too
		ErrorLog:                     slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	select {
	case err := <-served:
		return fmt.Errorf("listener stopped: %w", err)
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return errors.Join(fmt.Errorf("some requests did not finish: %w", err), srv.Close())
	}
	return nil
}
