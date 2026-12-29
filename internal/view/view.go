// Package view describes captured requests and replays as text that is safe to
// show on a terminal. The commands and the interactive screen share it.
package view

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gajendrarahul/porthook/internal/config"
	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
	"github.com/gajendrarahul/porthook/internal/webhook/signature"
)

// MaxBody is how much of a body is shown.
const MaxBody = 64 << 10

const timeFormat = "2006-01-02 15:04:05"

func field(label, value string) string { return fmt.Sprintf("  %-10s%s", label, output.Clean(value)) }

// Request describes a captured request, from which secrets have already been
// removed. The check is nil if it has no signature.
func Request(r webhook.Request, check *signature.Check, now time.Time) []string {
	lines := []string{
		output.Clean(r.Method) + " " + output.Clean(r.Target), "",
		field("ID", r.ID),
		field("Received", r.ReceivedAt.Local().Format(timeFormat+".000 MST")),
		field("From", r.RemoteAddr),
		field("Host", r.Host),
	}
	if check != nil {
		lines = append(lines, field("Signature", Signature(*check, now)))
	}
	lines = append(lines, "", "Headers")
	lines = append(lines, headers(r.Header)...)
	for _, name := range r.DroppedHeaders {
		lines = append(lines, "  "+output.Clean(name)+": (not stored)")
	}
	lines = append(lines, "", fmt.Sprintf("Body (%s)", config.FormatSize(r.Size)))
	return append(lines, body(r.Body)...)
}

// Signature says whether a signature is good, and what to do if it is not.
func Signature(c signature.Check, now time.Time) string {
	var s string
	switch c.Status {
	case signature.Valid:
		s = fmt.Sprintf("%s, valid (profile %s)", c.Scheme, c.Profile)
	case signature.Unverified:
		s = fmt.Sprintf("%s, not checked: no profile with a secret for it", c.Scheme)
	default:
		s = fmt.Sprintf("%s, not valid: malformed, or made with another secret", c.Scheme)
	}
	if c.Expired(now) {
		s += "; more than 5 minutes old, so a replay needs a new one"
	}
	return s
}

func headers(h http.Header) []string {
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(h)) {
		for _, v := range h[name] {
			lines = append(lines, "  "+output.Clean(name)+": "+output.Clean(v))
		}
	}
	return lines
}

func body(b []byte) []string {
	if len(b) == 0 {
		return []string{"  (empty)"}
	}
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return []string{"  (binary or compressed)"}
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, b, "", "  ") == nil {
		b = pretty.Bytes()
	}
	cut := len(b) > MaxBody
	if cut {
		b = bytes.ToValidUTF8(b[:MaxBody], nil) // may end inside a character
	}
	lines := strings.Split(output.CleanLines(strings.TrimSuffix(string(b), "\n")), "\n")
	if cut {
		lines = append(lines, "(cut here)")
	}
	return lines
}

// Plan describes a replay that has not been sent.
func Plan(p replay.Plan) []string {
	addrs := make([]string, len(p.Addresses))
	for i, a := range p.Addresses {
		addrs[i] = a.String()
	}
	return []string{
		field("Send", p.Method+" request "+p.RequestID),
		field("To", p.URL),
		field("Address", strings.Join(addrs, ", ")),
		field("Signature", string(p.Signature)),
	}
}

// PlanWarnings lists what may surprise the user about a replay.
func PlanWarnings(p replay.Plan) []string {
	var out []string
	if p.Expired {
		out = append(out, "The original signature is more than 5 minutes old, so the receiver will probably reject it. Re-sign it with --resign, or with s in the interactive screen.")
	}
	if len(p.Withheld) > 0 {
		out = append(out, "Credentials are not sent to another machine unless you use --send-credentials: "+strings.Join(p.Withheld, ", "))
	}
	if len(p.NotStored) > 0 {
		out = append(out, "These headers were not stored, so they are not sent: "+strings.Join(p.NotStored, ", "))
	}
	if p.SecretInURL {
		out = append(out, "The URL contains a parameter that looks like a secret, and it is sent to another machine.")
	}
	return out
}

// Outcome is a one-line result of a replay.
func Outcome(a webhook.Attempt) string {
	if a.Status == 0 {
		return "failed: " + output.Clean(a.Error)
	}
	s := fmt.Sprint(a.Status)
	if text := http.StatusText(a.Status); text != "" {
		s += " " + text
	}
	if a.Error != "" {
		s += ", but the response was cut off: " + output.Clean(a.Error)
	}
	return s
}

// Attempt describes a replay and its response.
func Attempt(a webhook.Attempt) []string {
	lines := []string{
		Outcome(a), "",
		field("To", a.URL),
		field("Took", Duration(a.Duration)),
		field("Signature", string(a.Signature)),
	}
	if len(a.Overridden) > 0 {
		lines = append(lines, field("Changed", strings.Join(a.Overridden, ", ")))
	}
	if a.Status == 0 {
		return lines
	}
	if location := a.Header.Get("Location"); location != "" && a.Status/100 == 3 {
		lines = append(lines, "", "Redirects are not followed. To send it there, use that URL as the destination.")
	}
	lines = append(lines, "", "Response headers")
	lines = append(lines, headers(a.Header)...)
	lines = append(lines, "", "Response body")
	lines = append(lines, body(a.Body)...)
	if a.Truncated {
		lines = append(lines, "(only the first 64 KiB were kept)")
	}
	return lines
}

// Duration writes a short length of time.
func Duration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%d ms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1f s", d.Seconds())
}

// Time writes a local time to the second.
func Time(t time.Time) string { return t.Local().Format(timeFormat) }

// Shorten cuts long text to a number of characters.
func Shorten(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-3]) + "..."
	}
	return s
}
