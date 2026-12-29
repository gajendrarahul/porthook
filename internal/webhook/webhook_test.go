package webhook

import (
	"net/http"
	"regexp"
	"slices"
	"testing"
)

func TestNewID(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := NewID()
		if !regexp.MustCompile(`^[a-z2-7]{12}$`).MatchString(id) || seen[id] {
			t.Fatalf("bad or repeated ID %q", id)
		}
		seen[id] = true
	}
}

func TestDropHeaders(t *testing.T) {
	h := http.Header{"Cookie": {"a"}, "X-Ok": {"b"}}
	if got := DropHeaders(h, []string{"proxy-authorization", "cookie"}); !slices.Equal(got, []string{"Cookie"}) {
		t.Errorf("dropped %v", got)
	}
	if len(h) != 1 {
		t.Errorf("left %v", h)
	}
}

func TestRedactHeader(t *testing.T) {
	r := NewRedactor([]string{"x-customer"})
	h := http.Header{}
	hidden := []string{
		"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie", "X-Api-Key", "X-Auth-Token", "X-Auth",
		"Stripe-Signature", "X-Hub-Signature-256", "X-Gitlab-Token", "Aws-Access-Key", "X-Customer",
	}
	shown := []string{"Content-Type", "User-Agent", "X-Github-Event", "X-Author", "X-Request-Id"}
	for _, name := range slices.Concat(hidden, shown) {
		h[name] = []string{"v1", "v2"}
	}
	got := r.Header(h)
	for _, name := range hidden {
		if !slices.Equal(got[name], []string{Redacted, Redacted}) {
			t.Errorf("%s is visible: %v", name, got[name])
		}
	}
	for _, name := range shown {
		if !slices.Equal(got[name], []string{"v1", "v2"}) {
			t.Errorf("%s was hidden", name)
		}
	}
	if h["Authorization"][0] != "v1" {
		t.Error("the original was changed")
	}
}

func TestIsCredential(t *testing.T) {
	r := NewRedactor([]string{"x-customer"})
	for name, want := range map[string]bool{"Authorization": true, "X-Customer": true, "Stripe-Signature": false, "Accept": false} {
		if got := r.IsCredential(name); got != want {
			t.Errorf("IsCredential(%s) = %v", name, got)
		}
	}
}

func TestRedactTarget(t *testing.T) {
	for in, want := range map[string]string{
		"/a":                          "/a",
		"/a?b=1&c=%20x&&d":            "/a?b=1&c=%20x&&d",
		"/a?token=s3cret&b=1":         "/a?token=[redacted]&b=1",
		"/a?api_key=x&Signature=y&z=": "/a?api_key=[redacted]&Signature=[redacted]&z=",
		"/token=x/monkey?q=key":       "/token=x/monkey?q=key",
	} {
		if got := (Redactor{}).Target(in); got != want {
			t.Errorf("Target(%q) = %q, want %q", in, got, want)
		}
	}
}
