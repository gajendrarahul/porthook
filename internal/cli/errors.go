package cli

import (
	"errors"

	"github.com/gajendrarahul/porthook/internal/ports"
	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
)

// Exit codes are part of the documented CLI contract. They are
// listed in docs/CLI_REFERENCE.md.
const (
	exitOK           = 0
	exitFailure      = 1
	exitUsage        = 2
	exitMissing      = 3
	exitPermission   = 4
	exitRefused      = 5
	exitStillRunning = 6 // or timed out
	exitNotAccepted  = 7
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
	case errors.Is(err, errForwardLoop):
		return exitRefused, "forward_loop"
	case errors.Is(err, errUnsafeOutput):
		return exitRefused, "unsafe_output"
	case errors.Is(err, replay.ErrDestination):
		return exitUsage, "invalid_usage"
	case errors.Is(err, replay.ErrBlocked):
		return exitRefused, "destination_blocked"
	case errors.Is(err, replay.ErrNotApproved):
		return exitRefused, "destination_not_approved"
	case errors.Is(err, replay.ErrTimeout):
		return exitStillRunning, "timed_out"
	case errors.Is(err, errNotAccepted):
		return exitNotAccepted, "not_accepted"
	case errors.Is(err, ports.ErrProtected):
		return exitRefused, "protected"
	case errors.Is(err, ports.ErrForceOnly):
		return exitRefused, "force_required"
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
