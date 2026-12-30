package adapter

import (
	"context"
	"fmt"
	"strings"

	claudesettings "github.com/xhd2015/agent-pro/agent/claude/settings"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var (
	_ sessionadapter.PermissionDefaultReader = (*Adapter)(nil)
	_ sessionadapter.PermissionDefaultWriter = (*Adapter)(nil)
)

// PermissionDefault reads the mode a new session of this source starts in from
// the user's Claude settings (`permissions.defaultMode`).
//
// The value reported is the one a new session actually runs under: the settings
// value when it names a mode this adapter knows, and the built-in
// bypassPermissions otherwise (a turn that asks for approval has nobody to
// answer it, so the adapter never starts one in an asking mode it did not read
// from a valid setting). A settings file that cannot be parsed is a refusal:
// "cannot read the file" and "the file names no default" are different answers.
func (a *Adapter) PermissionDefault(ctx context.Context) (sessiondata.PermissionDefaultRead, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PermissionDefaultRead{}, err
	}
	if _, err := claudesettings.DefaultMode(a.home); err != nil {
		return sessiondata.PermissionDefaultRead{}, fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, err)
	}
	return sessiondata.PermissionDefaultRead{
		Facts: sessiondata.PermissionDefaultFacts{
			Current:  a.defaultPermissionMode(),
			Options:  claudePermissionOptions(),
			Writable: true,
		},
	}, nil
}

// SetPermissionDefault writes `permissions.defaultMode` into the user's Claude
// settings, keeping every other key in the document.
//
// The write reaches sessions created after it: a live process keeps the mode it
// was launched with, and a session that already recorded one keeps it. A mode
// this adapter does not know is ErrPermissionPresetUnknown before anything is
// written; an unwritable settings file is ErrPermissionUnavailable.
func (a *Adapter) SetPermissionDefault(ctx context.Context, preset string, _ sessiondata.PermissionOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	preset = strings.TrimSpace(preset)
	if !isClaudePermissionMode(preset) {
		return "", fmt.Errorf("%w: %q", sessiondata.ErrPermissionPresetUnknown, preset)
	}
	if err := claudesettings.SetDefaultMode(a.home, preset); err != nil {
		return "", fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, err)
	}
	return preset, nil
}

// claudePermissionOptions is the gear table as the neutral option list, copied
// so a caller cannot edit the table through the answer.
func claudePermissionOptions() []sessiondata.PermissionOption {
	return append([]sessiondata.PermissionOption(nil), claudePermissionModes...)
}
