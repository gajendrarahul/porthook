// Package webhook holds what the webhook features share: captured requests and
// the rules for hiding their secrets.
package webhook

import (
	"crypto/rand"
	"errors"
	"net/http"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Errors that callers tell apart.
var (
	ErrNotFound  = errors.New("no captured request")
	ErrAmbiguous = errors.New("more than one captured request")
)

// Redacted replaces hidden values.
const Redacted = "[redacted]"

// Summary describes a captured request without its headers and body.
type Summary struct {
	ID          string
	ReceivedAt  time.Time
	Method      string
	Host        string
	Target      string // path and query, exactly as sent
	ContentType string
	Size        int64 // of the body
}

// Request is a captured request. It is never changed after capture.
type Request struct {
	Summary
	Proto          string
	RemoteAddr     string
	Header         http.Header
	DroppedHeaders []string // names of headers that were deliberately not kept
	Body           []byte   // as received, still compressed if the sender did so
}

const idLength = 12

// NewID returns a random ID.
func NewID() string { return strings.ToLower(rand.Text()[:idLength]) }

// DropHeaders removes the named headers from h and returns the canonical names
// of those that were present.
func DropHeaders(h http.Header, names []string) []string {
	var dropped []string
	for _, name := range names {
		name = textproto.CanonicalMIMEHeaderKey(name)
		if _, ok := h[name]; ok {
			delete(h, name)
			dropped = append(dropped, name)
		}
	}
	slices.Sort(dropped)
	return dropped
}

var (
	sensitiveHeader = regexp.MustCompile(`(?i)authorization|cookie|secret|token|password|signature|credential|api-?key|access-?key|^x-auth\b`)
	sensitiveParam  = regexp.MustCompile(`(?i)secret|token|passw|signature|^sig$|credential|key$|^auth`)
)

// Redactor hides secrets before requests are displayed.
type Redactor struct{ extra []string }

// NewRedactor returns a Redactor that also hides the named headers.
func NewRedactor(headers []string) Redactor {
	extra := make([]string, len(headers))
	for i, h := range headers {
		extra[i] = textproto.CanonicalMIMEHeaderKey(h)
	}
	return Redactor{extra}
}

func (r Redactor) hides(name string) bool {
	return sensitiveHeader.MatchString(name) || slices.Contains(r.extra, name)
}

// IsCredential reports whether a header could give access to something. A
// signature is secret-looking, but only proves who sent one particular body.
func (r Redactor) IsCredential(name string) bool {
	return r.hides(name) && !strings.Contains(strings.ToLower(name), "signature")
}

// Header returns a copy of h with sensitive values hidden.
func (r Redactor) Header(h http.Header) http.Header {
	out := h.Clone()
	for name, values := range out {
		if r.hides(name) {
			for i := range values {
				values[i] = Redacted
			}
		}
	}
	return out
}

// Target hides the values of query parameters whose names suggest a secret.
// Everything else is left exactly as it was sent.
func (Redactor) Target(target string) string {
	path, query, ok := strings.Cut(target, "?")
	if !ok {
		return target
	}
	params := strings.Split(query, "&")
	for i, p := range params {
		if name, _, ok := strings.Cut(p, "="); ok && sensitiveParam.MatchString(name) {
			params[i] = name + "=" + Redacted
		}
	}
	return path + "?" + strings.Join(params, "&")
}
