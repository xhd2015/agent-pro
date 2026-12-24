package sessiondata

import "errors"

// FailureClass is the runner-neutral bucket a caller maps a refusal or failure
// onto its own behaviour: an HTTP status, whether the same call may work later.
//
// It is the coarse answer a caller needs to act; the wrapped neutral error
// (`errors.Is`) names the precise situation, and a Refusal's Code stays the
// runner's own word for logs and an operator. A caller never branches on a
// message sentence.
type FailureClass string

const (
	// FailureInvalidRequest: the caller can make it work by fixing the request
	// (an unknown provider, model or effort; an option this runner cannot honour).
	FailureInvalidRequest FailureClass = "invalid-request"
	// FailureNotFound: the session, row or item the request names does not exist.
	FailureNotFound FailureClass = "not-found"
	// FailureConflict: the request is well formed but the current state refuses
	// it (busy, active, held by another process, a route fixed mid-session).
	FailureConflict FailureClass = "conflict"
	// FailureUnsupported: this runner cannot do the action at all in this build.
	FailureUnsupported FailureClass = "unsupported"
	// FailureUnavailable: the runner's service is not answering right now; the
	// same request may work later.
	FailureUnavailable FailureClass = "unavailable"
	// FailureInternal: an unexpected failure the caller can only report.
	FailureInternal FailureClass = "internal"
)

// Neutral errors a model-route refusal maps to. The runner's own code (dsh-go's
// NO_ADAPTER / UNKNOWN_MODEL, Codex's provider-not-configured, ...) stays in the
// Refusal's Code; a caller branches on these.
var (
	// ErrModelRouteUnknown means the runner does not serve the requested route:
	// an unknown provider or model, or an effort the model does not offer.
	ErrModelRouteUnknown = errors.New("this runner does not serve the requested model route")
	// ErrModelProviderNotConfigured means the runner's service cannot run the
	// provider this session's route is bound to in this build (an older Codex
	// app-server without a per-thread provider table, or a provider nobody restores).
	ErrModelProviderNotConfigured = errors.New("this session's model route needs a provider the runner cannot configure")
	// ErrModelProviderFixed means the session was opened on another provider and
	// the runner refuses to change a session's provider mid-session.
	ErrModelProviderFixed = errors.New("this session's model route cannot change provider mid-session")
	// ErrRequestRefused means the runner refused a request as malformed or not
	// applicable; its Code names which of its own words it used.
	ErrRequestRefused = errors.New("the runner refused the request")
)
