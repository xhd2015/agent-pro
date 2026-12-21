package sessiondata

import "errors"

// PermissionRead is one session's permission gear as its runner reports it.
//
// Facts describes the gear itself. Pending reports that the runner's read has
// not caught up (a fold still behind its log, a cache still warming): a caller
// keeps showing a reading state rather than treating an empty Current as "no
// gear".
//
// It is its own read result rather than a field on SessionFacts because a
// runner may have to read a durable record or a live service to answer it, and
// a board scan that only asks liveness must not pay that cost.
type PermissionRead struct {
	Facts   PermissionFacts `json:"facts"`
	Pending bool            `json:"pending,omitempty"`
}

// PermissionOptions carries what changing a session's gear needs that is not
// the preset itself. It stays small and runner-neutral: a runner's own inputs
// (a workspace directory, a named profile id) are read by the adapter from the
// session it owns and never travel through this DTO.
type PermissionOptions struct {
	// AllowServiceStart lets a runner start its own service when that service
	// is what records the session's gear (Codex's managed app-server). It is
	// the host's configuration decision, like ModelOptions.AllowServiceStart.
	AllowServiceStart bool
}

// Permission refusals a caller can tell apart without knowing the runner.
var (
	// ErrPermissionUnavailable reports that this session's gear cannot be
	// changed right now (the runner's service is not there, a turn owns the
	// session, or the runner cannot write). The gear was not changed.
	ErrPermissionUnavailable = errors.New("this session's permission cannot be changed right now")

	// ErrPermissionPresetUnknown reports a preset this runner does not offer.
	// It is a caller's refusal, not a transport failure, and an adapter must
	// never silently downgrade it to another offered preset.
	ErrPermissionPresetUnknown = errors.New("unknown permission preset")
)
