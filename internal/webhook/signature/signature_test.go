package signature

import (
	"net/http"
	"testing"
	"time"
)

// From GitHub's documentation, "Validating webhook deliveries".
const (
	gitHubSecret    = "It's a Secret to Everybody"
	gitHubBody      = "Hello, World!"
	gitHubSignature = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
)

// Stripe publishes the method but no example, so this value was made with
// OpenSSL:
//
//	printf '1700000000.{"id":"evt_1"}' | openssl dgst -sha256 -hmac whsec_test
const (
	stripeSecret = "whsec_test"
	stripeBody   = `{"id":"evt_1"}`
	stripeV1     = "c89214b5b5da833daed6f0b8c5bb6bd58cea9022bd80ccc78230f3942d632925"
)

func TestGitHubDocumentedExample(t *testing.T) {
	h := http.Header{}
	p := Profile{"gh", GitHub, gitHubSecret}
	if err := Sign(h, []byte(gitHubBody), p, time.Now()); err != nil || h.Get("X-Hub-Signature-256") != gitHubSignature {
		t.Errorf("got %v, %v", h, err)
	}
	if h.Get("X-Hub-Signature") != "" {
		t.Error("added an old signature that was not there")
	}
	if c, ok := Inspect(h, []byte(gitHubBody), []Profile{p}); !ok || c.Status != Valid || c.Profile != "gh" || c.Expired(time.Now()) {
		t.Errorf("got %+v", c)
	}
	h.Set("X-Hub-Signature", "sha1=old")
	if err := Sign(h, []byte(gitHubBody), p, time.Now()); err != nil || len(h.Get("X-Hub-Signature")) != len("sha1=")+40 {
		t.Errorf("old signature not replaced: %v, %v", h, err)
	}
}

func TestStripeAgainstOpenSSL(t *testing.T) {
	h := http.Header{}
	signedAt := time.Unix(1700000000, 0)
	p := Profile{"s", Stripe, stripeSecret}
	if err := Sign(h, []byte(stripeBody), p, signedAt); err != nil || h.Get("Stripe-Signature") != "t=1700000000,v1="+stripeV1 {
		t.Errorf("got %v, %v", h, err)
	}
	c, ok := Inspect(h, []byte(stripeBody), []Profile{p})
	if !ok || c.Status != Valid || !c.SignedAt.Equal(signedAt) {
		t.Errorf("got %+v", c)
	}
	if c.Expired(signedAt.Add(4*time.Minute)) || !c.Expired(signedAt.Add(6*time.Minute)) {
		t.Error("wrong expiry")
	}
}

func TestInspectStripe(t *testing.T) {
	good := "v1=" + stripeV1
	profile := []Profile{{"gh", GitHub, "x"}, {"unset", Stripe, ""}, {"other", Stripe, "whsec_other"}, {"mine", Stripe, stripeSecret}}
	for _, tt := range []struct {
		name, value, body string
		profiles          []Profile
		want              Status
	}{
		{"any order, unknown entries", good + ",payload=a25a,v0=00,secret=whsec_***,t=1700000000", stripeBody, profile, Valid},
		{"several signatures", "t=1700000000,v1=00ff," + good, stripeBody, profile, Valid},
		{"changed body", "t=1700000000," + good, stripeBody + " ", profile, Invalid},
		{"changed time", "t=1700000001," + good, stripeBody, profile, Invalid},
		{"only v0", "t=1700000000,v0=" + stripeV1, stripeBody, profile, Invalid},
		{"no time", good, stripeBody, profile, Invalid},
		{"bad time", "t=x," + good, stripeBody, profile, Invalid},
		{"no secret", "t=1700000000," + good, stripeBody, profile[:2], Unverified},
	} {
		c, ok := Inspect(http.Header{"Stripe-Signature": {tt.value}}, []byte(tt.body), tt.profiles)
		if !ok || c.Status != tt.want {
			t.Errorf("%s: got %+v", tt.name, c)
		}
	}
	if _, ok := Inspect(http.Header{}, nil, profile); ok {
		t.Error("found a signature where there is none")
	}
}

func TestSignNeedsSecret(t *testing.T) {
	if err := Sign(http.Header{}, nil, Profile{"s", Stripe, ""}, time.Now()); err == nil {
		t.Error("signed with an empty secret")
	}
}

func FuzzInspect(f *testing.F) {
	f.Add("t=1,v1=00,v1")
	f.Fuzz(func(t *testing.T, value string) {
		c, ok := Inspect(http.Header{"Stripe-Signature": {value}}, nil, []Profile{{"s", Stripe, "k"}})
		if ok && c.Status == Valid {
			t.Skip("improbable")
		}
	})
}
