// Package signature checks and creates the signatures that webhook senders
// attach to requests.
package signature

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // GitHub still sends this older signature
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Scheme is a way of signing requests.
type Scheme string

// Supported schemes.
const (
	Stripe Scheme = "stripe"
	GitHub Scheme = "github"
)

// StripeTolerance is how old a signature Stripe's own libraries accept by
// default.
const StripeTolerance = 5 * time.Minute

const (
	stripeHeader    = "Stripe-Signature"
	gitHubHeader    = "X-Hub-Signature-256"
	gitHubOldHeader = "X-Hub-Signature"
)

// ParseScheme returns the scheme with a name.
func ParseScheme(name string) (Scheme, error) {
	switch s := Scheme(name); s {
	case Stripe, GitHub:
		return s, nil
	}
	return "", fmt.Errorf("unknown signature scheme %q (use stripe or github)", name)
}

// Headers returns the names of the headers that a scheme uses.
func (s Scheme) Headers() []string {
	if s == Stripe {
		return []string{stripeHeader}
	}
	return []string{gitHubHeader, gitHubOldHeader}
}

// Detect returns the scheme whose signature a request carries.
func Detect(h http.Header) (Scheme, bool) {
	for _, s := range []Scheme{Stripe, GitHub} {
		if h.Get(s.Headers()[0]) != "" {
			return s, true
		}
	}
	return "", false
}

// Profile is a named secret.
type Profile struct {
	Name   string
	Scheme Scheme
	Secret string
}

// Status is the outcome of checking a signature.
type Status string

const (
	// Valid means that the signature matches a known secret. It may still be
	// too old for its receiver; see Check.Expired.
	Valid Status = "valid"
	// Invalid means that it matches none of the known secrets, or cannot be
	// understood.
	Invalid Status = "invalid"
	// Unverified means that there is no secret to check it with.
	Unverified Status = "unverified"
)

// Check describes the signature of a request.
type Check struct {
	Scheme   Scheme
	Status   Status
	Profile  string    // whose secret matched
	SignedAt time.Time // zero if the scheme has no timestamp
}

// Expired reports whether receivers will probably reject the signature because
// of its age.
func (c Check) Expired(now time.Time) bool {
	return !c.SignedAt.IsZero() && now.Sub(c.SignedAt) > StripeTolerance
}

// Inspect checks the signature of a request against every profile of the same
// scheme. It returns false if there is no signature.
func Inspect(h http.Header, body []byte, profiles []Profile) (Check, bool) {
	scheme, ok := Detect(h)
	if !ok {
		return Check{}, false
	}
	c := Check{Scheme: scheme, Status: Unverified}
	value := h.Get(scheme.Headers()[0])
	var stripe stripeSignature
	if scheme == Stripe {
		var err error
		if stripe, err = parseStripe(value); err != nil {
			c.Status = Invalid
			return c, true
		}
		c.SignedAt = stripe.time
	}
	for _, p := range profiles {
		if p.Scheme != scheme || p.Secret == "" {
			continue
		}
		c.Status = Invalid
		match := false
		if scheme == Stripe {
			match = stripe.matches(body, p.Secret)
		} else {
			match = hmac.Equal([]byte(value), []byte(gitHubValue("sha256", sha256.New, body, p.Secret)))
		}
		if match {
			c.Status, c.Profile = Valid, p.Name
			return c, true
		}
	}
	return c, true
}

// Sign replaces any signature of the profile's scheme with a new one.
func Sign(h http.Header, body []byte, p Profile, now time.Time) error {
	if p.Secret == "" {
		return errors.New("the signing secret is empty")
	}
	switch p.Scheme {
	case Stripe:
		t := strconv.FormatInt(now.Unix(), 10)
		h.Set(stripeHeader, "t="+t+",v1="+hex.EncodeToString(stripeMAC(t, body, p.Secret)))
	case GitHub:
		h.Set(gitHubHeader, gitHubValue("sha256", sha256.New, body, p.Secret))
		if h.Get(gitHubOldHeader) != "" {
			h.Set(gitHubOldHeader, gitHubValue("sha1", sha1.New, body, p.Secret))
		}
	default:
		return fmt.Errorf("unknown signature scheme %q", p.Scheme)
	}
	return nil
}

func gitHubValue(name string, h func() hash.Hash, body []byte, secret string) string {
	mac := hmac.New(h, []byte(secret))
	mac.Write(body)
	return name + "=" + hex.EncodeToString(mac.Sum(nil))
}

type stripeSignature struct {
	timestamp string // as signed
	time      time.Time
	v1        [][]byte
}

// parseStripe reads "t=...,v1=...". Stripe asks receivers to accept unknown
// entries, and any number and order of entries.
func parseStripe(value string) (stripeSignature, error) {
	var s stripeSignature
	for entry := range strings.SplitSeq(value, ",") {
		key, v, _ := strings.Cut(strings.TrimSpace(entry), "=")
		switch key {
		case "t":
			sec, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return s, errors.New("the timestamp is not a number")
			}
			s.timestamp, s.time = v, time.Unix(sec, 0)
		case "v1":
			if sig, err := hex.DecodeString(v); err == nil {
				s.v1 = append(s.v1, sig)
			}
		}
	}
	if s.timestamp == "" || len(s.v1) == 0 {
		return s, errors.New("the timestamp or signature is missing")
	}
	return s, nil
}

// matches accepts any v1 entry: there are several while a secret is replaced.
func (s stripeSignature) matches(body []byte, secret string) bool {
	want := stripeMAC(s.timestamp, body, secret)
	for _, got := range s.v1 {
		if hmac.Equal(got, want) {
			return true
		}
	}
	return false
}

func stripeMAC(timestamp string, body []byte, secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return mac.Sum(nil)
}
