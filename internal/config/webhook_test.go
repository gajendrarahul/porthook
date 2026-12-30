package config

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWebhookDefaults(t *testing.T) {
	cfg, err := Load(inputs(t, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.Webhook
	if w.Host.Value != "127.0.0.1" || w.Port.Value != 4780 || w.ResponseStatus.Value != 200 || w.MaxBodySize.Value != 5<<20 ||
		w.MaxConcurrent.Value != 32 || w.MaxAge.Value != 168*time.Hour || w.MaxRequests.Value != 1000 || w.MaxTotalSize.Value != 256<<20 ||
		!slices.Equal(w.DropHeaders.Value, []string{"Cookie", "Proxy-Authorization"}) || w.Port.Source != SourceDefault {
		t.Errorf("got %+v", w)
	}
}

func TestWebhookFromFile(t *testing.T) {
	contents := `webhook:
  host: "::1"
  port: 9999
  response_status: 202
  max_body_size: 1MiB
  drop_headers: []
  redact_headers: [x-customer, X-Customer]
  retention: {max_age: 2d, max_requests: unlimited, max_total_size: 10MiB}
`
	cfg, err := Load(inputs(t, &contents, nil))
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.Webhook
	if w.Host != (Setting[string]{"::1", SourceFile}) || w.Port.Value != 9999 || w.ResponseStatus.Value != 202 || w.MaxBodySize.Value != 1<<20 ||
		len(w.DropHeaders.Value) != 0 || !slices.Equal(w.RedactHeaders.Value, []string{"X-Customer"}) ||
		w.MaxAge.Value != 48*time.Hour || w.MaxRequests.Value != 0 || w.MaxTotalSize.Value != 10<<20 {
		t.Errorf("got %+v", w)
	}
}

func TestWebhookRejects(t *testing.T) {
	for value, want := range map[string]string{
		"port: 0":                               "webhook.port",
		"host: ''":                              "webhook.host",
		"response_status: 100":                  "webhook.response_status",
		"max_body_size: 5":                      "webhook.max_body_size",
		"max_concurrent: 0":                     "webhook.max_concurrent",
		"drop_headers: ['a b']":                 "webhook.drop_headers",
		"secret: abc":                           `unknown key "secret"`,
		"retention: {max_requests: 0}":          "unlimited",
		"retention: {max_age: 0}":               "unlimited",
		"retention: {max_age: soon}":            "webhook.retention.max_age",
		"retention: {max_requests: -1}":         "webhook.retention.max_requests",
		"retention: {max_total_size: 1KiB}":     "at least webhook.max_body_size",
		"{port: 0, retention: {max_age: soon}}": "webhook.port", // every problem is listed
	} {
		contents := "webhook:\n  " + value + "\n"
		_, err := Load(inputs(t, &contents, nil))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", value, err)
		}
	}
}

func TestUnits(t *testing.T) {
	for in, want := range map[string]int64{"300B": 300, "5MiB": 5 << 20, "2 KB": 2000, "1GiB": 1 << 30, "0B": 0, "5": 0, "-1B": 0, "9999999999GiB": 0, "MiB": 0} {
		if got, err := ParseSize(in); got != want || (err == nil) != (want != 0) {
			t.Errorf("ParseSize(%q) = %d, %v", in, got, err)
		}
	}
	for in, want := range map[string]time.Duration{"7d": 168 * time.Hour, "90m": 90 * time.Minute, "0d": 0, "-1h": 0, "99999999999d": 0, "d": 0, "7": 0} {
		if got, err := ParseAge(in); got != want || (err == nil) != (want != 0) {
			t.Errorf("ParseAge(%q) = %v, %v", in, got, err)
		}
	}
	for in, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1536: "1.5 KiB", 5 << 20: "5.0 MiB", 1 << 30: "1.0 GiB"} {
		if got := FormatSize(in); got != want {
			t.Errorf("FormatSize(%d) = %q", in, got)
		}
	}
}

func TestUserDataDir(t *testing.T) {
	env := func(vars map[string]string) func(string) (string, bool) {
		return func(k string) (string, bool) { v, ok := vars[k]; return v, ok }
	}
	home := func() (string, error) { return "/home/me", nil }
	for _, tt := range []struct {
		goos string
		vars map[string]string
		want string
	}{
		{"linux", nil, "/home/me/.local/share"},
		{"linux", map[string]string{"XDG_DATA_HOME": "/data"}, "/data"},
		{"linux", map[string]string{"XDG_DATA_HOME": "relative"}, "/home/me/.local/share"},
		{"darwin", map[string]string{"XDG_DATA_HOME": "/data"}, "/home/me/Library/Application Support"},
		{"windows", map[string]string{"LocalAppData": `C:\L`}, `C:\L`},
	} {
		if (tt.goos == "windows") != (runtime.GOOS == "windows") {
			continue // paths follow the rules of the system running the test
		}
		if got, err := userDataDir(tt.goos, env(tt.vars), home); got != tt.want || err != nil {
			t.Errorf("%s %v: got %q, %v", tt.goos, tt.vars, got, err)
		}
	}
	if _, err := userDataDir("windows", env(nil), home); err == nil {
		t.Error("windows: expected an error")
	}
	if _, err := userDataDir("linux", env(nil), func() (string, error) { return "", errors.New("no home") }); err == nil {
		t.Error("linux: expected an error")
	}
}
