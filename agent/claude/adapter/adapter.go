// Package adapter is the Claude Code runner's sessionadapter implementation.
//
// Claude Code has no daemon equivalent to Codex's app-server. Its official
// programmable surface is the Agent SDK transport: one `claude -p` process per
// active session, speaking bidirectional stream-json over stdin/stdout. The
// process carries consecutive turns and is closed after an idle timeout; the
// transcript remains the durable evidence. The adapter exposes the core
// capabilities of a session source: model catalog, session creation and
// listing, transcript/event reads, live session event subscription, message
// delivery (with images), and activity sensing.
package adapter

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	claudesettings "github.com/xhd2015/agent-pro/agent/claude/settings"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "claude-code"

// defaultPermissionMode is what a Claude turn runs under when neither the
// caller, the session nor the user's settings name a gear: non-interactive -p
// has no human to approve a prompt, so a mode that asks would deny tool calls
// instead of running the task.
//
// It is the fallback of last resort, not the first answer: a deployment that
// wrote `permissions.defaultMode` into its settings.json starts sessions in
// that mode instead (defaultPermissionModeFor below), which is what the
// permission-default read reports.
const defaultPermissionMode = "bypassPermissions"

// claudePermissionModeNames are the modes Claude Code accepts for a permission
// mode, in the order the product lists them. One table so the create-time
// resolver, the default read and the default write cannot disagree.
var claudePermissionModeNames = []string{"default", "acceptEdits", "auto", "bypassPermissions", "manual", "dontAsk", "plan"}

// isClaudePermissionMode reports whether a name is one this adapter knows.
func isClaudePermissionMode(mode string) bool {
	for _, name := range claudePermissionModeNames {
		if name == mode {
			return true
		}
	}
	return false
}

// defaultPermissionModeFor answers the mode a new session runs under in one
// Claude config home: the user's `permissions.defaultMode` when the settings
// name a mode this adapter knows, otherwise defaultPermissionMode.
//
// A settings file that cannot be read is answered with the fallback rather
// than an error: a broken settings file must not make every session creation
// fail, and the effective mode a session runs in is then the same one this
// answer reports.
func defaultPermissionModeFor(home string) string {
	mode, err := claudesettings.DefaultMode(home)
	if err != nil || mode == "" || !isClaudePermissionMode(mode) {
		return defaultPermissionMode
	}
	return mode
}

const (
	defaultIdleTimeout       = 10 * time.Minute
	defaultIdleSweepInterval = 30 * time.Second
)

// Options configure the claude adapter factory and the adapters it opens.
type Options struct {
	// Binary is the claude executable. Empty resolves "claude" on PATH.
	Binary string
	// CacheDir holds adapter-owned small indexes (the prompt identity map).
	// Empty derives a per-home directory under the user's cache directory.
	CacheDir string
	// IdleTimeout closes a live session process after this long without any
	// stdin/stdout event, provided it has no active turn. Zero means 10m.
	IdleTimeout time.Duration
	// IdleSweepInterval is how often the idle watcher checks a live session.
	// Zero means 30s.
	IdleSweepInterval time.Duration
}

var (
	_ sessionadapter.Adapter                 = (*Adapter)(nil)
	_ sessionadapter.SessionCreator          = (*Adapter)(nil)
	_ sessionadapter.PromptSender            = (*Adapter)(nil)
	_ sessionadapter.CommittedPromptFinder   = (*Adapter)(nil)
	_ sessionadapter.ModelCatalogReader      = (*Adapter)(nil)
	_ sessionadapter.ModelCatalogRefresher   = (*Adapter)(nil)
	_ sessionadapter.TranscriptReader        = (*Adapter)(nil)
	_ sessionadapter.EventSubscriber         = (*Adapter)(nil)
	_ sessionadapter.EventPumper             = (*Adapter)(nil)
	_ sessionadapter.ActivityEventPublisher  = (*Adapter)(nil)
	_ sessionadapter.SessionLiveness         = (*Adapter)(nil)
	_ sessionadapter.QueueReader             = (*Adapter)(nil)
	_ sessionadapter.PromptSteerSender       = (*Adapter)(nil)
	_ sessionadapter.CommandExecutor         = (*Adapter)(nil)
	_ sessionadapter.CompactionSummaryReader = (*Adapter)(nil)
	_ sessionadapter.UsageReader             = (*Adapter)(nil)
	_ sessionadapter.StatsReader             = (*Adapter)(nil)
	_ sessionadapter.TurnReader              = (*Adapter)(nil)
	_ sessionadapter.FactsReader             = (*Adapter)(nil)
	_ sessionadapter.UserRowsReader          = (*Adapter)(nil)
	_ sessionadapter.TurnOutcomeReporter     = (*Adapter)(nil)
	_ sessionadapter.SessionController       = (*Adapter)(nil)
	_ sessionadapter.SettlementReader        = (*Adapter)(nil)
	_ sessionadapter.ModelSelector           = (*Adapter)(nil)
	_ sessionadapter.SessionModelReader      = (*Adapter)(nil)
	_ sessionadapter.PermissionReader        = (*Adapter)(nil)
	_ sessionadapter.PermissionWriter        = (*Adapter)(nil)
	_ sessionadapter.PermissionSupport       = (*Adapter)(nil)
	_ sessionadapter.QuestionReader          = (*Adapter)(nil)
	_ sessionadapter.QuestionAnswerer        = (*Adapter)(nil)
	_ sessionadapter.ApprovalReader          = (*Adapter)(nil)
	_ sessionadapter.ApprovalAnswerer        = (*Adapter)(nil)
	_ sessionadapter.TitleReader             = (*Adapter)(nil)
	_ sessionadapter.TitleWriter             = (*Adapter)(nil)
	_ sessionadapter.TitleLister             = (*Adapter)(nil)
	_ sessionadapter.ToolPartReader          = (*Adapter)(nil)
	_ sessionadapter.MediaReader             = (*Adapter)(nil)
	_ sessionadapter.TranscriptRevisioner    = (*Adapter)(nil)
	_ sessionadapter.TranscriptFollower      = (*Adapter)(nil)
	_ sessionadapter.TranscriptSearcher      = (*Adapter)(nil)
	_ sessionadapter.SessionDescriber        = (*Adapter)(nil)
)

// NewFactory returns the sessionadapter factory for the claude runner kind.
func NewFactory(opts ...Options) sessionadapter.Factory {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	return factory{opts: o}
}

type factory struct {
	opts Options
}

func (factory) Kind() string { return RunnerKind }

func (f factory) Open(src sessiondata.Source) (sessionadapter.Adapter, error) {
	src = sessionadapter.NormalizeSource(src)
	if src.Runner != RunnerKind {
		return nil, fmt.Errorf("claude adapter cannot serve runner %q", src.Runner)
	}
	home := claudeConfigHome(src.Home)
	cacheDir := strings.TrimSpace(f.opts.CacheDir)
	if cacheDir == "" {
		cacheDir = defaultClaudeCacheDir(home)
	}
	a := &Adapter{
		src:                src,
		opts:               f.opts,
		home:               home,
		cacheDir:           cacheDir,
		turns:              map[string]*turn{},
		sessions:           map[string]*liveSession{},
		sessionOps:         map[string]*sync.Mutex{},
		sessionModels:      map[string]string{},
		sessionPermissions: map[string]string{},
		settlements:        map[string]settlementRecord{},
		leases:             map[string]*lease{},
		lastActivity:       map[string]sessiondata.ActivityState{},
		identities:         newIdentityStore(cacheDir),
		settings:           newSessionSettingsStore(home, cacheDir),
		hub:                newEventHub(),
		idleTimeout:        defaultIdleTimeout,
		idleSweepInterval:  defaultIdleSweepInterval,
	}
	if f.opts.IdleTimeout > 0 {
		a.idleTimeout = f.opts.IdleTimeout
	}
	if f.opts.IdleSweepInterval > 0 {
		a.idleSweepInterval = f.opts.IdleSweepInterval
	}
	return a, nil
}

// Adapter is one Claude source bound to the sessionadapter contract.
type Adapter struct {
	src      sessiondata.Source
	opts     Options
	home     string
	cacheDir string

	mu                 sync.Mutex
	turns              map[string]*turn
	sessions           map[string]*liveSession
	sessionOps         map[string]*sync.Mutex
	sessionModels      map[string]string
	sessionPermissions map[string]string
	settlements        map[string]settlementRecord
	settings           *sessionSettingsStore
	leases             map[string]*lease
	lastActivity       map[string]sessiondata.ActivityState
	idleTimeout        time.Duration
	idleSweepInterval  time.Duration

	identities *identityStore
	hub        *eventHub
}

type lease struct {
	Dir            string
	Model          string
	PermissionMode string
	At             int64
}

// Source answers the source this adapter was opened for.
func (a *Adapter) Source() sessiondata.Source { return a.src }

func claudeConfigHome(explicit string) string {
	if home := strings.TrimSpace(explicit); home != "" {
		return home
	}
	return claudesessions.ConfigHome("")
}

func (a *Adapter) binary() string {
	if binary := strings.TrimSpace(a.opts.Binary); binary != "" {
		return binary
	}
	return "claude"
}

func defaultClaudeCacheDir(home string) string {
	base, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(base) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(home)))
	return filepath.Join(base, "agent-pro", "claude", hex.EncodeToString(sum[:8]))
}

// childEnv is the parent environment plus the one variable that selects a
// non-default Claude config home. The default ~/.claude is left implicit so
// Claude keeps reading ~/.claude.json where its interactive session expects it.
func (a *Adapter) childEnv() []string {
	env := append([]string(nil), os.Environ()...)
	if strings.TrimSpace(a.home) == "" {
		return env
	}
	defaultHome := claudesessions.ConfigHome("")
	if defaultHome != "" && filepath.Clean(a.home) == filepath.Clean(defaultHome) {
		return env
	}
	return setEnvValue(env, claudesessions.EnvConfigDir, a.home)
}

func setEnvValue(env []string, key, value string) []string {
	prefix := key + "="
	out := env[:0]
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, prefix+value)
}

// resolvePermissionPreset answers the mode a new session is launched with: the
// gear the caller named, or the deployment's default when the caller named
// none. The default is read here rather than left to the CLI's own resolution,
// because a turn that asks for approval has nobody to answer it.
func (a *Adapter) resolvePermissionPreset(preset string) (string, error) {
	p := strings.TrimSpace(preset)
	if p == "" {
		return a.defaultPermissionMode(), nil
	}
	if isClaudePermissionMode(p) {
		return p, nil
	}
	return "", fmt.Errorf("%w: unsupported claude permission preset %q", sessiondata.ErrSessionCreateUnavailable, p)
}

// defaultPermissionMode is the mode a new session of this source starts in.
func (a *Adapter) defaultPermissionMode() string {
	return defaultPermissionModeFor(a.home)
}

// limitedBuffer keeps the last bytes of stderr without letting a chatty child
// grow memory without bound.
type limitedBuffer struct {
	limit int
	buf   []byte
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		b.limit = 64 << 10
	}
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.limit {
		copy(b.buf, b.buf[len(b.buf)-b.limit:])
		b.buf = b.buf[:b.limit]
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return strings.TrimSpace(string(b.buf))
}

// nowMs is a small seam for tests; production uses the wall clock.
var nowMs = func() int64 { return time.Now().UnixMilli() }
