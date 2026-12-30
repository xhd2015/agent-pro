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

// PermissionDefaultRead is the permission preset a NEW session of one runner
// starts in, as the runner itself reports it.
//
// It is a runner-level read, not a session's: the adapter is bound to one
// Source, so the answer belongs to that agent runner instance. It is separate
// from PermissionRead because the default lives in a deployment record (a
// settings document, a config file, a CLI default) rather than in a session's
// log, and a runner can expose either one without the other.
type PermissionDefaultRead struct {
	Facts PermissionDefaultFacts `json:"facts"`
}

// PermissionDefaultFacts is the deployment's default gear and the gears it may
// be set to.
//
// Current is the preset a session created with no explicit gear starts in, in
// the runner's own spelling: a configured preset when one governs, a
// runner-owned name when the deployment pinned something outside the canonical
// gears (a Codex permission profile, a Claude Code mode). It is empty when the
// runner cannot name the default it applies.
//
// Options are the presets a caller may set the default to. They are the same
// optional set as a session's gear options, and not the same list: a runner
// may offer a mode for one session that it refuses as a default (DSH's
// session-only Auto preset, the derived `custom` value).
//
// Writable says whether this runner accepts a change to that default right
// now. It is a fact of this read rather than a capability bit: a runner whose
// settings provider is read-only, or whose default is pinned by a managed
// requirement, can read its default and still refuse every write.
type PermissionDefaultFacts struct {
	Current  string             `json:"currentValue"`
	Options  []PermissionOption `json:"options,omitempty"`
	Writable bool               `json:"writable"`
}

// PermissionOptions carries what changing a permission needs that is not the
// preset itself: a session's gear, or the deployment default a new session
// starts in. It stays small and runner-neutral: a runner's own inputs (a
// workspace directory, a named profile id) are read by the adapter from the
// session or source it owns and never travel through this DTO.
type PermissionOptions struct {
	// AllowServiceStart lets a runner start its own service when that service
	// is what records the session's gear (Codex's managed app-server). It is
	// the host's configuration decision, like ModelOptions.AllowServiceStart.
	AllowServiceStart bool
}

// PermissionChangeEffect says what a permission change issued while a session
// has a turn running does. The zero value means the runner refuses a change
// while a turn runs: the write answers ErrPermissionUnavailable.
type PermissionChangeEffect string

const (
	// PermissionChangeImmediate applies the new gear to the remaining tool
	// calls of the running turn. A command already executing keeps the gear it
	// started under.
	PermissionChangeImmediate PermissionChangeEffect = "immediate"
	// PermissionChangeNextTurn records the new gear now and applies it from the
	// next turn; the running turn keeps its gear.
	PermissionChangeNextTurn PermissionChangeEffect = "next-turn"
)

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
