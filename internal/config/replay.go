package config

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gajendrarahul/porthook/internal/webhook/signature"
)

// Replay holds the effective replay settings.
type Replay struct {
	DefaultDestination Setting[string] // empty means that none is set
	AllowedHosts       Setting[[]string]
	Timeout            Setting[time.Duration]
}

// SignatureProfile names a signing secret without containing it.
type SignatureProfile struct {
	Name      string
	Scheme    signature.Scheme
	SecretEnv string // environment variable that holds the secret
}

type replayFile struct {
	DefaultDestination *string   `yaml:"default_destination"`
	AllowedHosts       *[]string `yaml:"allowed_hosts"`
	Timeout            *string   `yaml:"timeout"`
}

type signatureFile struct {
	Scheme    string `yaml:"scheme"`
	SecretEnv string `yaml:"secret_env"`
}

func resolveReplay(f replayFile) (Replay, error) {
	var errs []error
	r := Replay{
		DefaultDestination: pick(&errs, "replay.default_destination", f.DefaultDestination, "", destination),
		AllowedHosts:       pick(&errs, "replay.allowed_hosts", f.AllowedHosts, []string{}, hostNames),
		Timeout:            pick(&errs, "replay.timeout", f.Timeout, 30*time.Second, ParseAge),
	}
	return r, errors.Join(errs...)
}

// destination catches mistakes early. Replaying checks much more. The value is
// not repeated in errors because it could contain a password.
func destination(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return "", errors.New("must be a URL such as http://localhost:8000/webhooks, without a user name or password")
	}
	return s, nil
}

func hostNames(names []string) ([]string, error) {
	for _, n := range names {
		if err := CheckHost(n); err != nil {
			return nil, err
		}
	}
	return names, nil
}

// CheckHost accepts a host name or an IP address, without a scheme or port.
func CheckHost(s string) error {
	if _, err := netip.ParseAddr(s); err == nil {
		return nil
	}
	if s == "" || strings.ContainsAny(s, ":/*@?#[] ") {
		return fmt.Errorf("%q is not a plain host name such as staging.example.com", s)
	}
	return nil
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func resolveSignatures(f map[string]signatureFile) ([]SignatureProfile, error) {
	var out []SignatureProfile
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(f)) {
		p := f[name]
		scheme, err := signature.ParseScheme(p.Scheme)
		if err != nil {
			errs = append(errs, fmt.Errorf("signatures.%s.scheme in config file: %w", name, err))
		}
		if !envName.MatchString(p.SecretEnv) {
			// Not repeated: someone may have put the secret itself here.
			errs = append(errs, fmt.Errorf("signatures.%s.secret_env in config file: must be the name of an environment variable", name))
		}
		out = append(out, SignatureProfile{name, scheme, p.SecretEnv})
	}
	return out, errors.Join(errs...)
}
