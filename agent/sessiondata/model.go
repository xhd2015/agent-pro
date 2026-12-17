package sessiondata

import "errors"

// Model refusals a caller can tell apart without knowing the runner.
var (
	// ErrModelUnavailable reports that this session's model cannot be changed
	// right now: the runner's own service is not there to record it, or another
	// writer owns the session. The pick was not applied.
	ErrModelUnavailable = errors.New("this session's model cannot be changed right now")
)

// ModelCatalog is the routable model list of one configured agent runner: the
// models it can drive, the route it starts from, and whatever its own provider
// registry could not answer.
//
// It is the runner's answer, not a deployment's: two rows of one kind (two DSH
// homes, two Codex homes) have two catalogs, and an id that is valid in one is
// meaningless in the other. The route a caller picks from here is what it hands
// back to ModelSelector.SetModel.
//
// Failures are data, not an error: a provider that could not be listed leaves
// its groups out and says why here, and the rest of the catalog still answers.
type ModelCatalog struct {
	// Default is the route a session starts from when nothing has been chosen.
	Default ModelSelection `json:"default"`
	// Groups are the providers, in the runner's own order. A model is selectable
	// only when its own Unavailable is empty.
	Groups []ModelGroup `json:"groups"`
	// Failures are the providers whose listing failed.
	Failures []ModelCatalogFailure `json:"failures"`
}

// ModelGroup is one provider and the models it offers.
type ModelGroup struct {
	ID     string        `json:"id"`
	Name   string        `json:"name"`
	Models []ModelOption `json:"models"`
}

// ModelOption is one model a caller may put on a session.
type ModelOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Description is the runner's own sentence about what the model is for; a
	// runner that has none leaves it empty.
	Description string `json:"description,omitempty"`
	// Reasoning is the effort levels this model accepts and the one it defaults
	// to, when the runner exposes efforts at all.
	Reasoning *ModelReasoning `json:"reasoning,omitempty"`
	// Unavailable says why the model is listed but cannot be picked. Empty means
	// it can be.
	Unavailable string `json:"unavailable,omitempty"`
}

// ModelReasoning is one model's effort levels.
type ModelReasoning struct {
	Efforts       []ModelEffort `json:"efforts"`
	DefaultEffort string        `json:"defaultEffort,omitempty"`
}

// ModelEffort is one selectable reasoning effort of a model.
type ModelEffort struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ModelCatalogFailure is one provider whose listing failed.
type ModelCatalogFailure struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Message string `json:"message"`
}

// ModelOptions is what a model selection is carried with that is not the route
// itself.
type ModelOptions struct {
	// AllowServiceStart lets the runner start its own service (Codex's managed
	// app-server) when that service is what records a thread's model. It is the
	// caller's setting, not the runner's: an installation that turned the
	// runner's service off must not have it started by a model pick.
	AllowServiceStart bool
}
