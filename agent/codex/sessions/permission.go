package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

const (
	PermissionReadOnly         = "read-only"
	PermissionWorkspaceWrite   = "workspace-write"
	PermissionDangerFullAccess = "danger-full-access"
)

var (
	// ErrPermissionNoService reports that a write cannot be recorded because no
	// Codex app-server is serving this home and the caller did not allow starting
	// one.
	ErrPermissionNoService = errors.New("no codex app server is serving this home for a permission change")
	// ErrPermissionBusy reports a thread another writer owns.
	ErrPermissionBusy = errors.New("another writer owns this codex session")
	// ErrPermissionTurnRunning reports a write refused while the thread has a
	// turn in flight: Codex applies a settings change to subsequent turns, so
	// the page must not claim it is in force for the running one.
	ErrPermissionTurnRunning = errors.New("cannot change codex permission while a turn is running")
)

// PermissionOptions is the codex adapter's canonical gear table. The values
// match the three gears the product shows and the writer interprets them.
func PermissionOptions() []sessiondata.PermissionOption {
	return []sessiondata.PermissionOption{
		{
			Value:       PermissionReadOnly,
			Name:        PermissionReadOnly,
			Description: "Read files and run read-only commands; any write requires approval.",
			Sandbox:     "readOnly",
			Approval:    "on-request",
		},
		{
			Value:       PermissionWorkspaceWrite,
			Name:        PermissionWorkspaceWrite,
			Description: "Write inside the workspace and permitted temporary directories; wider retries require approval.",
			Sandbox:     "workspaceWrite",
			Approval:    "on-request",
		},
		{
			Value:       PermissionDangerFullAccess,
			Name:        PermissionDangerFullAccess,
			Description: "Full file access without approval prompts.",
			Sandbox:     "dangerFullAccess",
			Approval:    "never",
		},
	}
}

// PermissionApprovalPolicy answers the Codex approval policy paired with one
// canonical preset. It is used at thread creation (thread/start approvalPolicy)
// and at settings update so one gear has one pair everywhere.
func PermissionApprovalPolicy(preset string) (string, bool) {
	switch strings.TrimSpace(preset) {
	case PermissionReadOnly, PermissionWorkspaceWrite:
		return "on-request", true
	case PermissionDangerFullAccess:
		return "never", true
	default:
		return "", false
	}
}

// PermissionPolicies renders one gear as the thread settings update expects:
// the approvalPolicy string and the sandboxPolicy object. workspace-write needs
// the thread's cwd as its writable root; an absent cwd is refused rather than
// sent as an empty root list.
func PermissionPolicies(preset, cwd string) (approval string, sandboxPolicy map[string]any, err error) {
	preset = strings.TrimSpace(preset)
	approval, ok := PermissionApprovalPolicy(preset)
	if !ok {
		return "", nil, fmt.Errorf("%w: %q", sessiondata.ErrPermissionPresetUnknown, preset)
	}
	switch preset {
	case PermissionReadOnly:
		return approval, map[string]any{
			"type":          "readOnly",
			"networkAccess": false,
		}, nil
	case PermissionWorkspaceWrite:
		cwd = strings.TrimSpace(cwd)
		if cwd == "" {
			return "", nil, fmt.Errorf("workspace-write needs the thread's working directory")
		}
		return approval, map[string]any{
			"type":                "workspaceWrite",
			"writableRoots":       []string{cwd},
			"networkAccess":       false,
			"excludeTmpdirEnvVar": false,
			"excludeSlashTmp":     false,
		}, nil
	case PermissionDangerFullAccess:
		return approval, map[string]any{"type": "dangerFullAccess"}, nil
	}
	return "", nil, fmt.Errorf("%w: %q", sessiondata.ErrPermissionPresetUnknown, preset)
}

type permissionSample struct {
	facts sessiondata.PermissionFacts
	cwd   string
}

type permissionCacheEntry struct {
	size    int64
	modTime time.Time
	sample  permissionSample
}

var permissionRolloutCache sync.Map // path -> permissionCacheEntry

// ReadPermission answers a Codex session's gear from the live thread when the
// daemon already has it loaded, and from the latest rollout turn_context
// otherwise. A read never starts the daemon or loads a thread.
func ReadPermission(ctx context.Context, codexHome, sessionID string) (sessiondata.PermissionRead, error) {
	return ReadPermissionWithConfig(ctx, codexHome, sessionID, nil)
}

// ReadPermissionWithConfig is ReadPermission with the per-thread config every
// resume carries so a read probe does not clear compaction overrides.
func ReadPermissionWithConfig(ctx context.Context, codexHome, sessionID string, threadConfig *adhoc.CodexThreadConfig) (sessiondata.PermissionRead, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PermissionRead{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.PermissionRead{}, fmt.Errorf("codex session is required")
	}
	if sample, ok := permissionFromAppServer(ctx, codexHome, sessionID, threadConfig); ok {
		return sessiondata.PermissionRead{Facts: sample.facts}, nil
	}
	if path, err := Find(codexHome, sessionID); err == nil {
		sample := cachedRolloutPermission(path)
		return sessiondata.PermissionRead{Facts: sample.facts}, nil
	}
	return sessiondata.PermissionRead{Facts: sessiondata.PermissionFacts{Options: PermissionOptions()}}, nil
}

func permissionFromAppServer(ctx context.Context, codexHome, sessionID string, threadConfig *adhoc.CodexThreadConfig) (permissionSample, bool) {
	if _, err := os.Stat(appserver.SocketPath(codexHome)); err != nil {
		return permissionSample{}, false
	}
	callCtx, cancel := context.WithTimeout(ctx, appServerCallTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, codexHome)
	if err != nil {
		return permissionSample{}, false
	}
	defer client.Close()
	loaded, err := client.LoadedThreadIDs(callCtx)
	if err != nil || !containsString(loaded, sessionID) {
		return permissionSample{}, false
	}
	status, err := client.ResumeThreadWith(callCtx, appserver.ResumeParams{
		ThreadID: sessionID, Config: nonEmptyThreadConfig(threadConfig), ExcludeTurns: true,
	})
	if err != nil {
		return permissionSample{}, false
	}
	sample := sampleFromRaw(status.ApprovalPolicy, status.SandboxPolicy, activeProfileID(status.ActivePermissionProfile), status.Cwd)
	if !sample.facts.Recorded {
		return permissionSample{}, false
	}
	return sample, true
}

func activeProfileID(profile *appserver.ActivePermissionProfile) string {
	if profile == nil {
		return ""
	}
	return strings.TrimSpace(profile.ID)
}

func sampleFromRaw(approvalRaw, sandboxRaw json.RawMessage, profileID, cwd string) permissionSample {
	approval := approvalPolicyValue(approvalRaw)
	sandbox := sandboxPolicyType(sandboxRaw)
	recorded := approval != "" || sandbox != "" || strings.TrimSpace(profileID) != ""
	facts := sessiondata.PermissionFacts{
		Options:  PermissionOptions(),
		Sandbox:  sandbox,
		Approval: approval,
		Recorded: recorded,
	}
	if !recorded {
		return permissionSample{facts: facts}
	}
	if preset := canonicalPermissionPreset(sandbox, approval); preset != "" {
		facts.Current = preset
	} else if profileID = strings.TrimSpace(profileID); profileID != "" {
		facts.Current = profileID
	} else if sandbox != "" {
		facts.Current = sandbox
	} else {
		facts.Current = approval
	}
	return permissionSample{facts: facts, cwd: strings.TrimSpace(cwd)}
}

func canonicalPermissionPreset(sandbox, approval string) string {
	switch {
	case sandbox == "dangerFullAccess" && approval == "never":
		return PermissionDangerFullAccess
	case sandbox == "workspaceWrite" && approval == "on-request":
		return PermissionWorkspaceWrite
	case sandbox == "readOnly" && approval == "on-request":
		return PermissionReadOnly
	default:
		return ""
	}
}

func approvalPolicyValue(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var policy string
	if err := json.Unmarshal(raw, &policy); err == nil {
		return strings.TrimSpace(policy)
	}
	var granular struct {
		Granular json.RawMessage `json:"granular"`
	}
	if err := json.Unmarshal(raw, &granular); err == nil && len(granular.Granular) > 0 {
		return "granular"
	}
	return strings.TrimSpace(string(raw))
}

func sandboxPolicyType(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var policy struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &policy); err != nil {
		return ""
	}
	return strings.TrimSpace(policy.Type)
}

func cachedRolloutPermission(path string) permissionSample {
	info, err := os.Stat(path)
	if err != nil {
		return permissionSample{facts: sessiondata.PermissionFacts{Options: PermissionOptions()}}
	}
	if cached, ok := permissionRolloutCache.Load(path); ok {
		entry := cached.(permissionCacheEntry)
		if entry.size == info.Size() && entry.modTime.Equal(info.ModTime()) {
			return entry.sample
		}
	}
	sample := rolloutPermission(path)
	permissionRolloutCache.Store(path, permissionCacheEntry{
		size: info.Size(), modTime: info.ModTime(), sample: sample,
	})
	return sample
}

func rolloutPermission(path string) permissionSample {
	lines, err := readLines(path)
	if err != nil {
		return permissionSample{facts: sessiondata.PermissionFacts{Options: PermissionOptions()}}
	}
	var last permissionSample
	have := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var row struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal([]byte(trimmed), &row) != nil || row.Type != "turn_context" {
			continue
		}
		var ctx struct {
			ApprovalPolicy          json.RawMessage `json:"approval_policy"`
			SandboxPolicy           json.RawMessage `json:"sandbox_policy"`
			ActivePermissionProfile *struct {
				ID string `json:"id"`
			} `json:"active_permission_profile"`
			PermissionProfile json.RawMessage `json:"permission_profile"`
			Cwd               string          `json:"cwd"`
		}
		if json.Unmarshal(row.Payload, &ctx) != nil {
			continue
		}
		profileID := ""
		if ctx.ActivePermissionProfile != nil {
			profileID = strings.TrimSpace(ctx.ActivePermissionProfile.ID)
		}
		if len(ctx.ApprovalPolicy) == 0 && len(ctx.SandboxPolicy) == 0 && profileID == "" {
			continue
		}
		sample := sampleFromRaw(ctx.ApprovalPolicy, ctx.SandboxPolicy, profileID, ctx.Cwd)
		if sample.cwd == "" {
			sample.cwd = last.cwd
		}
		last = sample
		have = true
	}
	if !have {
		return permissionSample{facts: sessiondata.PermissionFacts{Options: PermissionOptions()}}
	}
	return last
}

// SetPermission writes one canonical preset onto a Codex thread's settings for
// subsequent turns. It requires the managed app-server (unless allowStart is
// false, where a stopped service is refused), refuses a thread another writer
// owns, and refuses while a turn is running.
func SetPermission(ctx context.Context, codexHome, sessionID, preset string, allowStart bool) error {
	return SetPermissionWithConfig(ctx, codexHome, sessionID, preset, allowStart, nil)
}

// SetPermissionWithConfig is SetPermission with the per-thread config the
// resume carries. A resumed thread without the config would lose its compaction
// overrides.
func SetPermissionWithConfig(ctx context.Context, codexHome, sessionID, preset string, allowStart bool, threadConfig *adhoc.CodexThreadConfig) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sessionID = strings.TrimSpace(sessionID)
	preset = strings.TrimSpace(preset)
	if sessionID == "" {
		return fmt.Errorf("codex session is required")
	}
	if _, ok := PermissionApprovalPolicy(preset); !ok {
		return fmt.Errorf("%w: %q", sessiondata.ErrPermissionPresetUnknown, preset)
	}
	if !AppServerReady(ctx, codexHome, allowStart) {
		return ErrPermissionNoService
	}
	callCtx, cancel := context.WithTimeout(ctx, appServerCallTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, codexHome)
	if err != nil {
		return ErrPermissionNoService
	}
	defer client.Close()

	loaded, loadErr := client.LoadedThreadIDs(callCtx)
	alreadyLoaded := loadErr == nil && containsString(loaded, sessionID)
	var cwd string
	if alreadyLoaded {
		info, err := client.ReadThread(callCtx, sessionID)
		if err != nil {
			return fmt.Errorf("read codex thread: %w", err)
		}
		if strings.EqualFold(strings.TrimSpace(info.Status), "active") {
			return ErrPermissionTurnRunning
		}
		cwd = strings.TrimSpace(info.Cwd)
	} else {
		status, err := client.ResumeThreadWith(callCtx, appserver.ResumeParams{
			ThreadID: sessionID, Config: nonEmptyThreadConfig(threadConfig), ExcludeTurns: true,
		})
		if err != nil {
			if codexWriterConflict(err) {
				return ErrPermissionBusy
			}
			return fmt.Errorf("load codex thread: %w", err)
		}
		if strings.EqualFold(strings.TrimSpace(status.Status), "active") {
			return ErrPermissionTurnRunning
		}
		cwd = strings.TrimSpace(status.Cwd)
	}
	if cwd == "" {
		if path, err := Find(codexHome, sessionID); err == nil {
			sample := cachedRolloutPermission(path)
			cwd = strings.TrimSpace(sample.cwd)
		}
	}
	approval, sandbox, err := PermissionPolicies(preset, cwd)
	if err != nil {
		return err
	}
	if err := client.ThreadSettingsUpdatePermission(callCtx, sessionID, approval, sandbox); err != nil {
		return fmt.Errorf("set codex thread permission: %w", err)
	}
	return nil
}

// PermissionCacheReset clears the rollout permission memo. Production never
// needs it: the cache is keyed by the file's own size and mtime. Tests that
// rewrite a fixture at the same size can call it to prove a fresh read.
func PermissionCacheReset() {
	permissionRolloutCache.Range(func(key, _ any) bool {
		permissionRolloutCache.Delete(key)
		return true
	})
}

// nonEmptyThreadConfig answers a pointer only when it carries something, so a
// nil or zero config keeps the plain resume path.
func nonEmptyThreadConfig(config *adhoc.CodexThreadConfig) *adhoc.CodexThreadConfig {
	if config == nil || config.Empty() {
		return nil
	}
	return config
}
