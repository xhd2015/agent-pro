package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var (
	_ sessionadapter.PermissionReader  = (*Adapter)(nil)
	_ sessionadapter.PermissionWriter  = (*Adapter)(nil)
	_ sessionadapter.PermissionSupport = (*Adapter)(nil)
)

// SupportedPermission reports this source's permission capability. The source
// carries what a gear change while a turn runs does: PermissionChangeImmediate
// applies it to the remaining tool calls and is what Node dsh and dsh-go
// accept; the zero value refuses the write mid-turn.
func (a *Adapter) SupportedPermission() sessionadapter.PermissionCapabilities {
	return sessionadapter.PermissionCapabilities{
		Read:         true,
		Write:        true,
		WhileRunning: a.src.PermissionWhileRunning,
		// The deployment's default for new sessions is its own settings
		// namespace: both readings are declared for the sources this adapter
		// serves, because Node dsh and dsh-go from v0.1.169 answer the same
		// settings/describe and settings/mutate calls.
		DefaultRead:  true,
		DefaultWrite: true,
	}
}

// Permission reads the session's gear from the permission fold.
//
// It reads only the fold already in hand; the caller asks for a fold refresh
// when the answer is Pending. The facts are still attached so options can be
// offered while a stale Current is withheld by the caller.
func (a *Adapter) Permission(ctx context.Context, sessionID string) (sessiondata.PermissionRead, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PermissionRead{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.PermissionRead{}, fmt.Errorf("session is required")
	}
	reader := a.peekFold
	if reader == nil {
		reader = a.fold
	}
	facts := a.factsFrom(reader, sessionID)
	read := sessiondata.PermissionRead{Pending: !facts.Fresh}
	if facts.Permission != nil {
		read.Facts = *facts.Permission
	}
	return read, nil
}

// SetPermission writes one session's gear through the DSH web RPC.
//
// DSH is the writer: the preset vocabulary, the three records a gear is made
// of and the accepted current value all stay there. Errors DSH states as a
// refusal are translated to the neutral permission refusals while keeping its
// sentence; transport failures are not permission refusals and stay as they
// are.
func (a *Adapter) SetPermission(ctx context.Context, sessionID, preset string, _ sessiondata.PermissionOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	sessionID = strings.TrimSpace(sessionID)
	preset = strings.TrimSpace(preset)
	if sessionID == "" {
		return "", fmt.Errorf("session is required")
	}
	if preset == "" {
		return "", fmt.Errorf("permission preset is required")
	}
	client, err := a.webClient()
	if err != nil {
		return "", err
	}
	current, err := client.PermissionPresetSet(ctx, sessionID, preset)
	if err != nil {
		var rpcErr *dshweb.RPCError
		if errors.As(err, &rpcErr) {
			message := strings.TrimSpace(rpcErr.Message)
			if message == "" {
				message = err.Error()
			}
			switch rpcErr.Code {
			case "gateway/bad-request", "gateway/arguments-invalid":
				return "", fmt.Errorf("%w: %s", sessiondata.ErrPermissionPresetUnknown, message)
			case "session/busy":
				return "", fmt.Errorf("%w: %s", sessiondata.ErrPermissionUnavailable, message)
			}
		}
		return "", err
	}
	return strings.TrimSpace(current), nil
}

var (
	_ sessionadapter.PermissionDefaultReader = (*Adapter)(nil)
	_ sessionadapter.PermissionDefaultWriter = (*Adapter)(nil)
)

// permissionSettingsNamespace is the profile entry id DSH's permission presets
// plugin owns, and therefore the settings namespace its one volatile field
// lives in.
const permissionSettingsNamespace = "permission"

// permissionSettingsField is the field naming the preset a new session starts
// in.
const permissionSettingsField = "defaultPreset"

// PermissionDefault reads the deployment's default gear for new sessions from
// DSH's settings document.
//
// Node dsh and dsh-go answer the same settings/describe call over the web
// client this adapter already holds, so one path serves both. A deployment
// whose settings provider is read-only still answers the value and reports
// Writable false; a runner without the settings surface (an older build) or a
// web client that cannot reach it answers ErrPermissionUnavailable with the
// runner's own words rather than inventing a default.
func (a *Adapter) PermissionDefault(ctx context.Context) (sessiondata.PermissionDefaultRead, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PermissionDefaultRead{}, err
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.PermissionDefaultRead{}, fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, err)
	}
	describe, err := client.SettingsDescribe(ctx)
	if err != nil {
		return sessiondata.PermissionDefaultRead{}, fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, err)
	}
	view, ok := describe.Namespace(permissionSettingsNamespace)
	if !ok {
		return sessiondata.PermissionDefaultRead{}, fmt.Errorf("%w: this deployment exposes no %s settings namespace",
			sessiondata.ErrPermissionUnavailable, permissionSettingsNamespace)
	}
	current := ""
	if raw, present := view.Value[permissionSettingsField]; present && len(raw) > 0 {
		if err := json.Unmarshal(raw, &current); err != nil {
			return sessiondata.PermissionDefaultRead{}, fmt.Errorf("%w: %s.%s is not a preset name: %v",
				sessiondata.ErrPermissionUnavailable, permissionSettingsNamespace, permissionSettingsField, err)
		}
	}
	return sessiondata.PermissionDefaultRead{
		Facts: sessiondata.PermissionDefaultFacts{
			Current:  strings.TrimSpace(current),
			Options:  folds.PermissionOptions(),
			Writable: describe.Writable,
		},
	}, nil
}

// SetPermissionDefault writes the deployment's default gear for new sessions
// into DSH's settings document.
//
// The write names the revision this adapter just read, so a concurrent editor
// is refused rather than overwritten; one conflict is re-read and re-applied
// (that is what the runner's refusal asks a caller to do), a second one is
// ErrPermissionUnavailable. A read-only provider, an unknown namespace and a
// rejected value all answer ErrPermissionUnavailable with DSH's own sentence.
// The returned value is the preset the settings document now reports, not the
// spelling this caller asked for.
func (a *Adapter) SetPermissionDefault(ctx context.Context, preset string, _ sessiondata.PermissionOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	preset = strings.TrimSpace(preset)
	known := false
	for _, option := range folds.PermissionOptions() {
		if option.Value == preset {
			known = true
			break
		}
	}
	if !known {
		return "", fmt.Errorf("%w: %q", sessiondata.ErrPermissionPresetUnknown, preset)
	}
	client, err := a.webClient()
	if err != nil {
		return "", fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, err)
	}
	ops := []dshweb.SettingsPathOp{{Op: "set", Path: []string{permissionSettingsField}, Value: preset}}
	for attempt := 0; attempt < 2; attempt++ {
		describe, err := client.SettingsDescribe(ctx)
		if err != nil {
			return "", fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, err)
		}
		view, ok := describe.Namespace(permissionSettingsNamespace)
		if !ok {
			return "", fmt.Errorf("%w: this deployment exposes no %s settings namespace",
				sessiondata.ErrPermissionUnavailable, permissionSettingsNamespace)
		}
		if !describe.Writable {
			return "", fmt.Errorf("%w: this deployment's settings provider is read-only", sessiondata.ErrPermissionUnavailable)
		}
		revision := view.Revision
		written, err := client.SettingsMutate(ctx, permissionSettingsNamespace, ops, &revision)
		if err == nil {
			return permissionSettingsValue(written), nil
		}
		var rpcErr *dshweb.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == "settings/conflict" && attempt == 0 {
			// The document moved between our read and our write. Read it again
			// and re-apply: a conflict is a retry, not a failure.
			continue
		}
		return "", fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, err)
	}
	return "", fmt.Errorf("%w: the settings document kept changing while it was written", sessiondata.ErrPermissionUnavailable)
}

// permissionSettingsValue reads the field a write answered with, falling back
// to empty when the namespace reports none.
func permissionSettingsValue(view dshweb.SettingsNamespaceView) string {
	raw, present := view.Value[permissionSettingsField]
	if !present || len(raw) == 0 {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return strings.TrimSpace(value)
}
