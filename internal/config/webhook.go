package config

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"time"
)

// Setting is a resolved value and where it came from.
type Setting[T any] struct {
	Value  T
	Source Source
}

// Webhook holds the effective webhook settings. A retention value of 0 means
// unlimited.
type Webhook struct {
	Host           Setting[string]
	Port           Setting[int]
	ResponseStatus Setting[int]
	MaxBodySize    Setting[int64]
	MaxConcurrent  Setting[int]
	DropHeaders    Setting[[]string]
	RedactHeaders  Setting[[]string]
	MaxAge         Setting[time.Duration]
	MaxRequests    Setting[int]
	MaxTotalSize   Setting[int64]
}

type webhookFile struct {
	Host           *string   `yaml:"host"`
	Port           *int      `yaml:"port"`
	ResponseStatus *int      `yaml:"response_status"`
	MaxBodySize    *string   `yaml:"max_body_size"`
	MaxConcurrent  *int      `yaml:"max_concurrent"`
	DropHeaders    *[]string `yaml:"drop_headers"`
	RedactHeaders  *[]string `yaml:"redact_headers"`
	Retention      struct {
		MaxAge       *string `yaml:"max_age"`
		MaxRequests  *string `yaml:"max_requests"`
		MaxTotalSize *string `yaml:"max_total_size"`
	} `yaml:"retention"`
}

func resolveWebhook(f webhookFile) (Webhook, error) {
	var errs []error
	w := Webhook{
		Host:           pick(&errs, "webhook.host", f.Host, "127.0.0.1", nonEmpty),
		Port:           pick(&errs, "webhook.port", f.Port, 4780, inRange(1, 65535)),
		ResponseStatus: pick(&errs, "webhook.response_status", f.ResponseStatus, 200, CheckStatus),
		MaxBodySize:    pick(&errs, "webhook.max_body_size", f.MaxBodySize, 5<<20, ParseSize),
		MaxConcurrent:  pick(&errs, "webhook.max_concurrent", f.MaxConcurrent, 32, inRange(1, 1024)),
		DropHeaders:    pick(&errs, "webhook.drop_headers", f.DropHeaders, []string{"Cookie", "Proxy-Authorization"}, headerNames),
		RedactHeaders:  pick(&errs, "webhook.redact_headers", f.RedactHeaders, []string{}, headerNames),
		MaxAge:         pick(&errs, "webhook.retention.max_age", f.Retention.MaxAge, 7*24*time.Hour, limit(ParseAge)),
		MaxRequests: pick(&errs, "webhook.retention.max_requests", f.Retention.MaxRequests, 1000, limit(func(s string) (int, error) {
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 {
				return 0, fmt.Errorf("%q is not a whole number", s)
			}
			return n, nil
		})),
		MaxTotalSize: pick(&errs, "webhook.retention.max_total_size", f.Retention.MaxTotalSize, 256<<20, limit(ParseSize)),
	}
	if len(errs) == 0 && w.MaxTotalSize.Value != 0 && w.MaxTotalSize.Value < w.MaxBodySize.Value {
		errs = append(errs, errors.New("webhook.retention.max_total_size in config file: must be at least webhook.max_body_size"))
	}
	return w, errors.Join(errs...)
}

// pick converts a value from the file, or uses the default if there is none.
func pick[In, Out any](errs *[]error, key string, value *In, fallback Out, convert func(In) (Out, error)) Setting[Out] {
	if value == nil {
		return Setting[Out]{fallback, SourceDefault}
	}
	v, err := convert(*value)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s in config file: %w", key, err))
	}
	return Setting[Out]{v, SourceFile}
}

func nonEmpty(s string) (string, error) {
	if s == "" {
		return "", errors.New("must not be empty")
	}
	return s, nil
}

func inRange(low, high int) func(int) (int, error) {
	return func(n int) (int, error) {
		if n < low || n > high {
			return 0, fmt.Errorf("%d is out of range (%d-%d)", n, low, high)
		}
		return n, nil
	}
}

// CheckStatus accepts status codes that can end a response.
func CheckStatus(n int) (int, error) {
	if n < 200 || n > 599 {
		return 0, fmt.Errorf("%d is not a final HTTP status (200-599)", n)
	}
	return n, nil
}

// limit adds the word "unlimited", which becomes 0, and rejects a plain 0.
func limit[T comparable](parse func(string) (T, error)) func(string) (T, error) {
	return func(s string) (T, error) {
		var zero T
		switch s {
		case Unlimited:
			return zero, nil
		case "0":
			return zero, errZeroLimit
		}
		v, err := parse(s)
		if err == nil && v == zero {
			return zero, errZeroLimit
		}
		return v, err
	}
}

var headerToken = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")

// CheckHeaderName accepts names that HTTP allows.
func CheckHeaderName(s string) error {
	if !headerToken.MatchString(s) {
		return fmt.Errorf("%q is not a header name", s)
	}
	return nil
}

func headerNames(names []string) ([]string, error) {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if err := CheckHeaderName(n); err != nil {
			return nil, err
		}
		out = append(out, http.CanonicalHeaderKey(n))
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// UserDataDir returns the directory for application data. The standard library
// has no equivalent of os.UserConfigDir for it.
func UserDataDir(lookupEnv func(string) (string, bool), home func() (string, error)) (string, error) {
	return userDataDir(runtime.GOOS, lookupEnv, home)
}

func userDataDir(goos string, lookupEnv func(string) (string, bool), home func() (string, error)) (string, error) {
	if goos == "windows" {
		if dir, _ := lookupEnv("LocalAppData"); dir != "" {
			return dir, nil
		}
		return "", errors.New("find the user data directory: %LocalAppData% is not set")
	}
	if goos != "darwin" {
		// The specification says to ignore relative paths.
		if dir, _ := lookupEnv("XDG_DATA_HOME"); filepath.IsAbs(dir) {
			return dir, nil
		}
	}
	dir, err := home()
	if err != nil {
		return "", fmt.Errorf("find the user data directory: %w", err)
	}
	if goos == "darwin" {
		return filepath.Join(dir, "Library", "Application Support"), nil
	}
	return filepath.Join(dir, ".local", "share"), nil
}
