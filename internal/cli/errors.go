package cli

import (
	"errors"

	"github.com/gajendrarahul/porthook/internal/ports"
	"github.com/gajendrarahul/porthook/internal/webhook"
)

// Exit codes are part of the documented CLI contract. Codes for later
// milestones are listed in docs/TDD.md and added when a command returns them.
const (
	exitOK           = 0
	exitFailure      = 1
	exitUsage        = 2
	exitMissing      = 3
	exitPermission   = 4
	exitRefused      = 5
	exitStillRunning = 6
)

var (
	errNotConfirmed      = errors.New("cancelled; nothing was changed")
	errNeedsConfirmation = errors.New("confirmation is required; add --yes if you are sure")
)

// notFoundError means that the thing the user named does not exist.
type notFoundError struct{ msg string }

func (e notFoundError) Error() string { return e.msg }

// usageError marks invalid arguments or configuration.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

// classify maps an error to its exit code and its JSON error code.
func classify(err error) (exit int, code string) {
	var usage usageError
	var missing notFoundError
	switch {
	case err == nil:
		return exitOK, ""
	case errors.As(err, &usage):
		return exitUsage, "invalid_usage"
	case errors.As(err, &missing):
		return exitMissing, "not_found"
	case errors.Is(err, ports.ErrNotFound), errors.Is(err, webhook.ErrNotFound):
		return exitMissing, "not_found"
	case errors.Is(err, ports.ErrPermission):
		return exitPermission, "permission_denied"
	case errors.Is(err, ports.ErrOwnerUnknown):
		return exitPermission, "owner_unknown"
	case errors.Is(err, ports.ErrAmbiguous):
		return exitRefused, "ambiguous_target"
	case errors.Is(err, webhook.ErrAmbiguous):
		return exitRefused, "ambiguous_id"
	case errors.Is(err, errRemoteBind):
		return exitRefused, "remote_not_allowed"
	case errors.Is(err, errUnsafeOutput):
		return exitRefused, "unsafe_output"
	case errors.Is(err, ports.ErrProtected):
		return exitRefused, "protected"
	case errors.Is(err, ports.ErrTargetChanged):
		return exitRefused, "target_changed"
	case errors.Is(err, errNotConfirmed):
		return exitRefused, "cancelled"
	case errors.Is(err, errNeedsConfirmation):
		return exitRefused, "confirmation_required"
	case errors.Is(err, ports.ErrStillRunning):
		return exitStillRunning, "still_running"
	case errors.Is(err, ports.ErrUnsupported):
		return exitFailure, "unsupported_platform"
	default:
		return exitFailure, "internal"
	}
}
