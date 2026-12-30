package sessions

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexconfig "github.com/xhd2015/agent-pro/agent/codex/config"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The deployment's default gear for new Codex sessions lives in the user's
// config.toml, in one of two shapes that must not be mixed:
//
//   - the beta permission profiles: `default_permissions = ":workspace"` (or a
//     custom profile name declared under [permissions.<name>]);
//   - the older pair: `approval_policy` + `sandbox_mode`.
//
// A read answers whichever the configuration uses: the permission-profiles
// shape first, the pair second, and the file's absence as "Codex applies its
// own composed default". A write keeps the shape the deployment already uses —
// writing `sandbox_mode` beside `default_permissions` is a configuration Codex
// refuses, so a profile deployment gets its profile key written instead.
//
// `config/read` through the app-server is the effective answer (built-in
// defaults and layering included) when a server is already serving this home;
// without one the file itself is read, since that is what Codex reads at
// startup. A read never starts a service.

// Codex's built-in permission profile names, keyed by the canonical preset
// they mean.
var codexPermissionProfiles = map[string]string{
	PermissionReadOnly:         ":read-only",
	PermissionWorkspaceWrite:   ":workspace",
	PermissionDangerFullAccess: ":danger-full-access",
}

// ReadDefaultPermission answers the gear a new Codex session of this home
// starts in, as the runner reports it.
func ReadDefaultPermission(ctx context.Context, codexHome string) (sessiondata.PermissionDefaultRead, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PermissionDefaultRead{}, err
	}
	codexHome = strings.TrimSpace(codexHome)
	if codexHome == "" {
		return sessiondata.PermissionDefaultRead{}, fmt.Errorf("codex home is required")
	}
	facts := sessiondata.PermissionDefaultFacts{
		Options:  PermissionOptions(),
		Writable: true,
	}
	// A server already serving this home answers the effective configuration
	// (layered, built-in defaults included) and the admin requirements. One
	// that is not running is not started for a read.
	if AppServerReady(ctx, codexHome, false) {
		callCtx, cancel := context.WithTimeout(ctx, appServerCallTimeout)
		defer cancel()
		client, err := appserver.Dial(callCtx, codexHome)
		if err == nil {
			defer client.Close()
			if read, readErr := client.ConfigRead(callCtx, false); readErr == nil {
				facts.Current = permissionDefaultFromConfig(read.Config)
				if requirements, reqErr := client.ConfigRequirementsRead(callCtx); reqErr == nil {
					facts.Writable = facts.Writable && requirementsAllowDefault(requirements, facts.Options)
				}
				return sessiondata.PermissionDefaultRead{Facts: facts}, nil
			}
		}
	}
	config, err := codexconfig.ReadFile(filepath.Join(codexHome, codexconfig.DefaultConfigFile))
	if err != nil {
		return sessiondata.PermissionDefaultRead{}, fmt.Errorf("%w: read codex config: %v", sessiondata.ErrPermissionUnavailable, err)
	}
	current, _ := permissionDefaultFromFile(config)
	facts.Current = current
	return sessiondata.PermissionDefaultRead{Facts: facts}, nil
}

// SetDefaultPermission writes the gear a new Codex session of this home starts
// in.
func SetDefaultPermission(ctx context.Context, codexHome, preset string, allowStart bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	codexHome = strings.TrimSpace(codexHome)
	preset = strings.TrimSpace(preset)
	if codexHome == "" {
		return "", fmt.Errorf("codex home is required")
	}
	approval, ok := PermissionApprovalPolicy(preset)
	if !ok {
		return "", fmt.Errorf("%w: %q", sessiondata.ErrPermissionPresetUnknown, preset)
	}
	if !AppServerReady(ctx, codexHome, allowStart) {
		return "", fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, ErrPermissionNoService)
	}
	callCtx, cancel := context.WithTimeout(ctx, appServerCallTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, codexHome)
	if err != nil {
		return "", fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, ErrPermissionNoService)
	}
	defer client.Close()

	for attempt := 0; attempt < 2; attempt++ {
		read, err := client.ConfigRead(callCtx, false)
		if err != nil {
			return "", fmt.Errorf("%w: read codex config: %v", sessiondata.ErrPermissionUnavailable, err)
		}
		edits := permissionDefaultEdits(preset, approval, read.Config)
		if err := client.ConfigBatchWrite(callCtx, edits); err != nil {
			if appserver.IsConfigConflict(err) && attempt == 0 {
				// Another writer moved the document between the read and this
				// write: read it again and re-apply, which is what the refusal
				// asks for.
				continue
			}
			return "", fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, err)
		}
		return preset, nil
	}
	return "", fmt.Errorf("%w: the codex configuration kept changing while it was written", sessiondata.ErrPermissionUnavailable)
}

// permissionDefaultFromFile maps the user's config.toml onto the preset a new
// session starts in, and reports which shape the file uses.
func permissionDefaultFromFile(config *codexconfig.Config) (current string, profiles bool) {
	if config == nil {
		return "", false
	}
	if profile := strings.TrimSpace(config.DefaultPermissions); profile != "" {
		return presetForPermissionProfile(profile), true
	}
	if current := canonicalPermissionPreset(
		configSandboxType(config.SandboxMode), strings.TrimSpace(config.ApprovalPolicy)); current != "" {
		return current, false
	}
	if sandbox := strings.TrimSpace(config.SandboxMode); sandbox != "" {
		return sandbox, false
	}
	return strings.TrimSpace(config.ApprovalPolicy), false
}

// permissionDefaultFromConfig maps the effective configuration document onto
// the preset a new session starts in. The document is Codex's own config
// shape, so the same two key sets apply.
func permissionDefaultFromConfig(config map[string]json.RawMessage) (current string) {
	stringOf := func(key string) string {
		raw, present := config[key]
		if !present || len(raw) == 0 {
			return ""
		}
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return ""
		}
		return strings.TrimSpace(value)
	}
	if profile := stringOf("default_permissions"); profile != "" {
		return presetForPermissionProfile(profile)
	}
	approval := stringOf("approval_policy")
	sandbox := stringOf("sandbox_mode")
	if preset := canonicalPermissionPreset(configSandboxType(sandbox), approval); preset != "" {
		return preset
	}
	if sandbox != "" {
		return sandbox
	}
	return approval
}

// permissionDefaultEdits builds the writes for one preset in the shape the
// configuration already uses.
func permissionDefaultEdits(preset, approval string, config map[string]json.RawMessage) []appserver.ConfigEdit {
	if raw, present := config["default_permissions"]; present && len(raw) > 0 {
		var profile string
		if json.Unmarshal(raw, &profile) == nil && strings.TrimSpace(profile) != "" {
			return []appserver.ConfigEdit{{
				KeyPath:       "default_permissions",
				Value:         codexPermissionProfiles[preset],
				MergeStrategy: "replace",
			}}
		}
	}
	// The older pair travels together: a write that moved only one of them
	// would describe a gear no preset names.
	return []appserver.ConfigEdit{
		{KeyPath: "approval_policy", Value: approval, MergeStrategy: "replace"},
		{KeyPath: "sandbox_mode", Value: preset, MergeStrategy: "replace"},
	}
}

// presetForPermissionProfile maps a Codex permission profile name onto the
// canonical preset it means, or answers the profile's own name when it is a
// deployment's custom one.
func presetForPermissionProfile(profile string) string {
	profile = strings.TrimSpace(profile)
	for preset, name := range codexPermissionProfiles {
		if name == profile {
			return preset
		}
	}
	return profile
}

// configSandboxType maps config.toml's sandbox_mode spelling onto the sandbox
// policy type the canonical mapping speaks.
func configSandboxType(mode string) string {
	switch strings.TrimSpace(mode) {
	case "read-only":
		return "readOnly"
	case "workspace-write":
		return "workspaceWrite"
	case "danger-full-access":
		return "dangerFullAccess"
	default:
		return strings.TrimSpace(mode)
	}
}

// requirementsAllowDefault reports whether at least one offered preset the
// deployment could be set to is still allowed by the admin requirements. No
// requirements mean every preset is allowed.
func requirementsAllowDefault(requirements *appserver.ConfigRequirements, options []sessiondata.PermissionOption) bool {
	if requirements == nil {
		return true
	}
	approvals := map[string]bool{}
	for _, policy := range requirements.AllowedApprovalPolicies {
		approvals[strings.TrimSpace(policy)] = true
	}
	sandboxes := map[string]bool{}
	for _, mode := range requirements.AllowedSandboxModes {
		sandboxes[strings.TrimSpace(mode)] = true
	}
	for _, option := range options {
		approval, ok := PermissionApprovalPolicy(option.Value)
		if !ok {
			continue
		}
		if len(approvals) > 0 && !approvals[approval] {
			continue
		}
		if len(sandboxes) > 0 && !sandboxes[option.Value] {
			continue
		}
		return true
	}
	return false
}
