package config

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook/signature"
)

func TestReplaySettings(t *testing.T) {
	cfg, err := Load(inputs(t, nil, nil))
	if err != nil || cfg.Replay.DefaultDestination.Value != "" || len(cfg.Replay.AllowedHosts.Value) != 0 || cfg.Replay.Timeout.Value != 30*time.Second || len(cfg.Signatures) != 0 {
		t.Errorf("defaults: %+v, %v", cfg.Replay, err)
	}
	contents := `replay:
  default_destination: http://localhost:8000/hook
  allowed_hosts: [staging.example.com, "fd00::1"]
  timeout: 5s
signatures:
  b: {scheme: github, secret_env: GH_SECRET}
  a: {scheme: stripe, secret_env: STRIPE_SECRET}
`
	cfg, err = Load(inputs(t, &contents, nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Replay.DefaultDestination != (Setting[string]{"http://localhost:8000/hook", SourceFile}) || len(cfg.Replay.AllowedHosts.Value) != 2 || cfg.Replay.Timeout.Value != 5*time.Second {
		t.Errorf("got %+v", cfg.Replay)
	}
	if want := []SignatureProfile{{"a", signature.Stripe, "STRIPE_SECRET"}, {"b", signature.GitHub, "GH_SECRET"}}; !slices.Equal(cfg.Signatures, want) {
		t.Errorf("got %+v", cfg.Signatures)
	}
}

func TestReplayRejects(t *testing.T) {
	for contents, want := range map[string]string{
		"replay: {default_destination: 'localhost:8000'}":              "replay.default_destination",
		"replay: {default_destination: 'http://me:hunter2@host'}":      "replay.default_destination",
		"replay: {allowed_hosts: ['*.example.com']}":                   "replay.allowed_hosts",
		"replay: {allowed_hosts: ['http://example.com']}":              "replay.allowed_hosts",
		"replay: {allowed_hosts: ['example.com:80']}":                  "replay.allowed_hosts",
		"replay: {timeout: 0s}":                                        "replay.timeout",
		"signatures: {a: {scheme: md5, secret_env: X}}":                "signatures.a.scheme",
		"signatures: {a: {scheme: stripe}}":                            "signatures.a.secret_env",
		"signatures: {a: {scheme: stripe, secret_env: whsec-hunter2}}": "signatures.a.secret_env",
		"signatures: {a: {scheme: stripe, secret: hunter2}}":           `unknown key "secret"`,
	} {
		_, err := Load(inputs(t, &contents, nil))
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %v", contents, err)
		}
	}
}
