package web

import (
	"context"
	"encoding/json"
)

// The settings Remote namespace: one deployment-wide configuration document a
// page reads and edits, addressed by namespace key. The permission default is
// the one namespace eluc uses, but these two methods keep DSH's own wire shape
// (namespaces, path edits, expectedRevision) so one client serves Node dsh and
// dsh-go without either side knowing the other exists.
//
// The answer is DSH's own: a namespace view carries the resolved value beside
// the user layer that overrides it, at the revision a write has to name. A
// stale write is refused with the code `settings/conflict` and carries the
// revision the caller should have read; a value the namespace will not take is
// `settings/rejected`. Both arrive as an *RPCError, and the caller classifies
// by code, never by the sentence.

// SettingsPathOp is one path-addressed edit inside a settings namespace.
type SettingsPathOp struct {
	// Op is "set" or "unset".
	Op string `json:"op"`
	// Path addresses one field; the empty path is the section root.
	Path []string `json:"path"`
	// Value is the field value for a set.
	Value any `json:"value,omitempty"`
}

// SettingsNamespaceView is one namespace as settings/describe reports it.
type SettingsNamespaceView struct {
	NS       string                     `json:"ns"`
	Value    map[string]json.RawMessage `json:"value"`
	User     map[string]json.RawMessage `json:"user,omitempty"`
	Revision int                        `json:"revision"`
}

// SettingsDescribe is the answer of settings/describe.
type SettingsDescribe struct {
	// Writable reports whether the profile behind this backend accepts writes.
	// A read-only provider answers the values and refuses every write.
	Writable    bool                    `json:"writable"`
	HasDocument bool                    `json:"hasDocument"`
	Namespaces  []SettingsNamespaceView `json:"namespaces"`
}

// Namespace returns one namespace's view.
func (d SettingsDescribe) Namespace(ns string) (SettingsNamespaceView, bool) {
	for _, view := range d.Namespaces {
		if view.NS == ns {
			return view, true
		}
	}
	return SettingsNamespaceView{}, false
}

// SettingsDescribe reads every settings namespace this backend exposes.
func (c Client) SettingsDescribe(ctx context.Context) (SettingsDescribe, error) {
	var describe SettingsDescribe
	if err := c.rpc(ctx, "settings/describe", map[string]any{}, &describe); err != nil {
		return SettingsDescribe{}, err
	}
	return describe, nil
}

// SettingsMutate applies path-addressed edits to one namespace's stored user
// section, resolved against the section as stored.
//
// expectedRevision is the revision the caller read; nil writes unconditionally.
// The key is omitted rather than sent as null when the caller has none, because
// the generated client omits an optional argument the same way.
func (c Client) SettingsMutate(ctx context.Context, ns string, ops []SettingsPathOp, expectedRevision *int) (SettingsNamespaceView, error) {
	args := map[string]any{"ns": ns, "ops": ops}
	if expectedRevision != nil {
		args["expectedRevision"] = *expectedRevision
	}
	var view SettingsNamespaceView
	if err := c.rpc(ctx, "settings/mutate", args, &view); err != nil {
		return SettingsNamespaceView{}, err
	}
	return view, nil
}
