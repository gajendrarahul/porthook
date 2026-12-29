package cli

import "errors"

// Exit codes are part of the documented CLI contract. Codes for later
// milestones are listed in docs/TDD.md and added when a command returns them.
const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

// usageError marks invalid arguments or configuration.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

// classify maps an error to its exit code and its JSON error code.
func classify(err error) (exit int, code string) {
	var usage usageError
	switch {
	case err == nil:
		return exitOK, ""
	case errors.As(err, &usage):
		return exitUsage, "invalid_usage"
	default:
		return exitFailure, "internal"
	}
}
