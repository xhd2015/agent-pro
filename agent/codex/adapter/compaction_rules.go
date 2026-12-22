package adapter

import (
	"context"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var (
	_ sessionadapter.CompactionRulesReader  = (*Adapter)(nil)
	_ sessionadapter.CompactionRulesWriter  = (*Adapter)(nil)
	_ sessionadapter.CompactionRulesSupport = (*Adapter)(nil)
)

// codexCompactionMinVersion is the oldest Codex verified to accept both
// per-thread compaction keys (model_post_turn_compact_threshold_percent as an
// integer u8, model_auto_compact_token_limit as an integer token count). Older
// versions ignore unknown config keys silently, so they must answer unsupported.
var codexCompactionMinVersion = [3]int{0, 179, 0}

var codexVersionPattern = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// SupportedCompactionRules reports whether this source's Codex binary supports
// the compaction rules. The version probe is cached per adapter; an unreadable
// version answers false rather than claiming support.
func (a *Adapter) SupportedCompactionRules() sessionadapter.CompactionRulesCapabilities {
	a.compactionMu.Lock()
	defer a.compactionMu.Unlock()
	if !a.compactionProbed {
		a.compactionProbed = true
		versionFn := a.opts.CodexVersion
		if versionFn == nil {
			versionFn = defaultCodexVersion
		}
		if version, err := versionFn(context.Background()); err == nil &&
			codexVersionAtLeast(version, codexCompactionMinVersion) {
			a.compactionCaps = sessionadapter.CompactionRulesCapabilities{Read: true, Write: true}
		}
	}
	return a.compactionCaps
}

// CompactionRules answers the rules last applied to this source.
func (a *Adapter) CompactionRules(context.Context) (sessiondata.CompactionRules, error) {
	return a.compactionRulesSnapshot(), nil
}

func (a *Adapter) compactionRulesSnapshot() sessiondata.CompactionRules {
	a.compactionMu.Lock()
	defer a.compactionMu.Unlock()
	return a.compactionRules
}

// SetCompactionRules stores the neutral rule pair for this source. The values
// are applied on every subsequent thread start or resume (Codex does not persist
// per-thread config with the rollout); zero clears them.
func (a *Adapter) SetCompactionRules(ctx context.Context, rules sessiondata.CompactionRules) error {
	if err := sessiondata.ValidateCompactionRules(rules); err != nil {
		return err
	}
	if rules.Percent > 0 {
		percent := codexCompactionPercent(rules.Percent)
		if percent < 1 || percent > 100 {
			return fmt.Errorf("%w: codex supports integer percentages from 1 to 100, got %v%%", sessiondata.ErrCompactionRulesInvalid, rules.Percent*100)
		}
	}
	if !a.SupportedCompactionRules().Write {
		return fmt.Errorf("%w: compaction rules for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	a.compactionMu.Lock()
	a.compactionRules = rules
	a.compactionMu.Unlock()
	return nil
}

// codexCompactionPercent turns the neutral (0,1) fraction into Codex's integer
// u8 percent. 0.8 -> 80, 0.805 -> 81.
func codexCompactionPercent(percent float64) int {
	return int(math.Round(percent * 100))
}

// compactionThreadConfig compiles the stored rules into the per-thread config
// every thread start/resume carries. Nil means no rules: no config field is sent
// and a resume omits the keys, which is how Codex clears a previous override.
func (a *Adapter) compactionThreadConfig() *adhoc.CodexThreadConfig {
	rules := a.compactionRulesSnapshot()
	if rules.Empty() {
		return nil
	}
	overrides := adhoc.CodexCompactionOverrides{AbsoluteTokens: rules.AbsoluteTokens}
	if rules.Percent > 0 {
		percent := codexCompactionPercent(rules.Percent)
		if percent < 1 || percent > 100 {
			return nil
		}
		overrides.Percent = percent
	}
	if overrides.Empty() {
		return nil
	}
	config := adhoc.CodexThreadConfig{}.WithCompaction(overrides)
	return &config
}

// withCompaction merges the source's compaction overrides into a base config
// (the provider table of an adhoc launch, or nil for a native thread).
func (a *Adapter) withCompaction(base *adhoc.CodexThreadConfig) *adhoc.CodexThreadConfig {
	own := a.compactionThreadConfig()
	if own == nil {
		return base
	}
	if base == nil {
		return own
	}
	merged := base.Merge(*own)
	return &merged
}

// resumeThread joins one thread carrying the source's compaction overrides. A
// source without rules keeps the plain no-config resume.
func (a *Adapter) resumeThread(ctx context.Context, client *appserver.Client, sessionID string) (appserver.ThreadStatus, error) {
	config := a.compactionThreadConfig()
	if config == nil {
		return client.ResumeThread(ctx, sessionID)
	}
	return client.ResumeThreadWith(ctx, appserver.ResumeParams{
		ThreadID:     sessionID,
		Config:       config,
		ExcludeTurns: true,
	})
}

// defaultCodexVersion runs the installed Codex binary's --version with a short
// bound so a capability question can never hang the settings page.
func defaultCodexVersion(ctx context.Context) (string, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	out, err := exec.CommandContext(ctx, "codex", "--version").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// codexVersionAtLeast compares the first semantic version in the version text.
func codexVersionAtLeast(version string, want [3]int) bool {
	match := codexVersionPattern.FindStringSubmatch(version)
	if match == nil {
		return false
	}
	for i := 0; i < 3; i++ {
		got, err := strconv.Atoi(match[i+1])
		if err != nil {
			return false
		}
		if got != want[i] {
			return got > want[i]
		}
	}
	return true
}
