package webhook

import (
	"net/http"
	"time"
)

// SignatureMode says which signature a replay carried.
type SignatureMode string

// Signature modes.
const (
	SignatureNone       SignatureMode = "none"
	SignatureOriginal   SignatureMode = "original"
	SignatureResigned   SignatureMode = "resigned"
	SignatureOverridden SignatureMode = "overridden" // set by hand with a header
)

// Attempt is the outcome of replaying a request once.
type Attempt struct {
	ID         string
	RequestID  string
	StartedAt  time.Time
	Duration   time.Duration
	URL        string // with secrets hidden
	Signature  SignatureMode
	Overridden []string    // names of headers set or removed by the user
	Status     int         // 0 if there was no response
	Header     http.Header // with secrets hidden
	Body       []byte      // possibly only the start
	Truncated  bool
	Error      string // set if there was no complete response
}

// Succeeded reports whether the destination accepted the request.
func (a Attempt) Succeeded() bool { return a.Error == "" && a.Status >= 200 && a.Status < 300 }
