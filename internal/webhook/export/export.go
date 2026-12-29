// Package export turns captured requests into commands for other tools.
package export

import (
	"bytes"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
)

const (
	// maxInlineBody stays below Linux's 128 KiB limit for one argument, even
	// if quoting makes the text longer.
	maxInlineBody = 32 << 10
	// curl asks the server before sending a body larger than about 1 MB.
	expectThreshold = 1_000_000
)

// ErrNeedsFile means that the body cannot be part of a command line.
var ErrNeedsFile = errors.New("the body is binary or too long for a command line; use --output to write it to a file")

// Curl returns a POSIX shell command that sends the request to a URL. If
// bodyFile is set, the command reads the body from it.
func Curl(r webhook.Request, url, bodyFile string) (string, error) {
	args := []string{"curl", "--globoff", "--path-as-is"}
	if r.Method == http.MethodHead && len(r.Body) == 0 {
		args = append(args, "--head")
	} else {
		args = append(args, "--request "+quote(r.Method))
	}
	args = append(args, "--url "+quote(url))

	h := replay.Headers(r.Header)
	names := make([]string, 0, len(h))
	for name := range h {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		for _, v := range h[name] {
			if v == "" {
				args = append(args, "--header "+quote(name+";")) // curl's way to send an empty value
			} else {
				args = append(args, "--header "+quote(name+": "+v))
			}
		}
	}

	hasLength := r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch
	sendsData := len(r.Body) > 0 || hasLength
	// Stop curl from adding headers that the original did not have.
	added := []string{"Accept", "User-Agent"}
	if sendsData {
		added = append(added, "Content-Type")
	}
	if len(r.Body) >= expectThreshold {
		added = append(added, "Expect")
	}
	for _, name := range added {
		if _, ok := h[name]; !ok {
			args = append(args, "--header "+quote(name+":"))
		}
	}

	switch {
	case bodyFile != "" && len(r.Body) > 0:
		args = append(args, "--data-binary "+quote("@"+bodyFile))
	case NeedsFile(r.Body):
		return "", ErrNeedsFile
	case sendsData:
		// Unlike --data, --data-raw does not treat a leading @ as a file.
		args = append(args, "--data-raw "+quote(string(r.Body)))
	}
	return strings.Join(args, " \\\n  "), nil
}

// NeedsFile reports whether a body cannot be written in a command.
func NeedsFile(body []byte) bool {
	return len(body) > maxInlineBody || !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0
}

// quote makes one shell argument. Inside single quotes nothing is special
// except the quote itself.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
