package agenttty

import (
	"context"
	"fmt"
	"strings"
	"time"

	claudetty "github.com/xhd2015/agent-pro/agent/claude/tty"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

const (
	// Hard inject-ready wait before first prompt inject (waitForBannerRemote).
	bannerWaitTimeout      = 3 * time.Minute
	codexBannerWaitTimeout = 3 * time.Minute
	// openComposerWaitTimeout: --open inject waits this long for a composer
	// glyph. MCP chrome does not block (unlike waitForBannerRemoteOpts).
	openComposerWaitTimeout = 8 * time.Second
	// acceptCodexTrustNoTrustGrace: if we never see a trust modal, do not burn
	// the full timeout on empty/loading scrollback (resume reopen hang).
	acceptCodexTrustNoTrustGrace = 4 * time.Second
	bannerPollInterval           = 75 * time.Millisecond
)

// bannerSnapshotText is the scrollback source for waitForBannerRemoteOpts.
// Tests replace it; production uses ttywatch.SnapshotText.
var bannerSnapshotText = func(listenAddr, sessionID string) (string, error) {
	return ttywatch.SnapshotText(listenAddr, sessionID)
}

type runConfig struct {
	runnerID       string
	bannerProvider string
	bannerMarkers  []string
}

func waitForBannerRemote(ctx context.Context, listenAddr, sessionID, provider string, markers []string) error {
	return waitForBannerRemoteOpts(ctx, listenAddr, sessionID, provider, markers, 0, nil)
}

// waitForBannerRemoteOpts is waitForBannerRemote with optional timeout override
// and abort (e.g. registry agent exited during open/resume).
func waitForBannerRemoteOpts(ctx context.Context, listenAddr, sessionID, provider string, markers []string, timeout time.Duration, abort func() bool) error {
	waitTimeout := bannerWaitTimeout
	if isCodexProvider(provider) {
		waitTimeout = codexBannerWaitTimeout
	}
	if timeout > 0 {
		waitTimeout = timeout
	}
	deadline := time.Now().Add(waitTimeout)
	trustPromptAccepted := false
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if abort != nil && abort() {
			return fmt.Errorf("%s agent exited before TUI banner", provider)
		}
		snapshot, err := bannerSnapshotText(listenAddr, sessionID)
		if err != nil {
			time.Sleep(bannerPollInterval)
			continue
		}
		scrollback := []byte(snapshot)
		if codexTrustPromptDetected(scrollback, provider) && !trustPromptAccepted {
			trustPromptAccepted = true
			if err := ttywatch.SendMessage(listenAddr, sessionID, "", true); err != nil {
				return err
			}
			time.Sleep(bannerPollInterval)
			continue
		}
		// MCP boot can last arbitrarily long: do not burn inject-ready budget.
		// Abort / ctx still stop the wait. Clock restarts when MCP chrome leaves.
		if isCodexProvider(provider) && codexMCPServersStarting(scrollback) {
			deadline = time.Now().Add(waitTimeout)
			time.Sleep(bannerPollInterval)
			continue
		}
		// Grok: use OpenReady so modern starting/busy/idle chrome succeeds and the
		// project-directory modal does not (legacy "grok build" false-positive).
		if isGrokProvider(provider) {
			if OpenReady(scrollback) {
				return nil
			}
		} else if bannerDetectedConfig(scrollback, provider, markers) {
			return nil
		}
		time.Sleep(bannerPollInterval)
	}
	return fmt.Errorf("%s TUI banner not detected", provider)
}

// waitForOpenComposer waits until the Codex composer is visible, including
// while MCP chrome still says Starting MCP servers. Used only by --open inject.
// Headless inject still uses waitForBannerRemoteOpts (MCP is not inject-ready).
func waitForOpenComposer(ctx context.Context, listenAddr, sessionID, provider string, timeout time.Duration, abort func() bool) {
	if timeout <= 0 {
		timeout = openComposerWaitTimeout
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if abort != nil && abort() {
			return
		}
		snapshot, err := bannerSnapshotText(listenAddr, sessionID)
		if err == nil {
			scrollback := []byte(snapshot)
			if !codexTrustPromptDetected(scrollback, provider) {
				// claude-tty: the open path uses the same readiness definition as
				// the headless path (CheckWritable), so the two cannot drift.
				if isClaudeProvider(provider) {
					if claudetty.CheckWritable(scrollback).Ready {
						return
					}
				} else if hasCodexPromptMarker(stripPlain(scrollback)) ||
					strings.Contains(stripPlain(scrollback), "OpenAI Codex") {
					// Codex keeps its historical rule: the open path injects while
					// MCP chrome is still running, which bannerDetectedConfig
					// deliberately treats as not-ready for the headless path.
					return
				}
			}
		}
		time.Sleep(bannerPollInterval)
	}
}

// acceptCodexTrustRemote soft-polls for the directory trust modal and sends Enter.
// Used by --open (which does not hard-wait on banner) so sendable is not blocked
// by trust or a false "update available" classification of the enter footer.
//
// Returns when: trust cleared + chrome looks ready, abort fires, no-trust grace
// elapses without a trust modal, or timeout.
func acceptCodexTrustRemote(ctx context.Context, listenAddr, sessionID, provider string, timeout time.Duration, abort func() bool) {
	if !isCodexProvider(provider) && !isClaudeProvider(provider) {
		return
	}
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	deadline := time.Now().Add(timeout)
	accepted := false
	// Start grace from first loop so unreachable/empty TTY does not burn full timeout.
	noTrustSince := time.Now()
	sawTrust := false
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if abort != nil && abort() {
			return
		}
		snapshot, err := ttywatch.SnapshotText(listenAddr, sessionID)
		if err != nil {
			if !sawTrust && time.Since(noTrustSince) >= acceptCodexTrustNoTrustGrace {
				return
			}
			time.Sleep(bannerPollInterval)
			continue
		}
		scrollback := []byte(snapshot)
		if codexTrustPromptDetected(scrollback, provider) {
			sawTrust = true
			noTrustSince = time.Time{} // reset; wait for clear
			if !accepted {
				_ = ttywatch.SendMessage(listenAddr, sessionID, "", true)
				accepted = true
			}
			time.Sleep(bannerPollInterval)
			continue
		}
		// Trust cleared; optionally wait briefly for idle chrome.
		plain := stripPlain(scrollback)
		if hasCodexPromptMarker(plain) ||
			strings.Contains(plain, "OpenAI Codex") || bannerDetectedConfig(scrollback, provider, nil) {
			return
		}
		// Never saw a trust modal: do not burn full timeout on empty/loading TUI
		// (was the main "hang forever" on resume reopen before attach).
		if !sawTrust {
			if noTrustSince.IsZero() {
				noTrustSince = time.Now()
			} else if time.Since(noTrustSince) >= acceptCodexTrustNoTrustGrace {
				return
			}
		} else if accepted {
			// Trust accepted but chrome not ready yet: keep polling until deadline.
		}
		time.Sleep(bannerPollInterval)
	}
}

func bannerDetectedConfig(scrollback []byte, provider string, markers []string) bool {
	plain := stripPlain(scrollback)
	// claude-tty: readiness has exactly one definition, shared with the registry's
	// writable check. Matching advertisement copy ("OpenAI Codex", "Grok ›",
	// "refactor <filepath>") silently breaks whenever the TUI text changes, and a
	// missing branch here made waitForBannerRemote consume its full 3-minute
	// budget and then soft-skip the inject, so the first prompt was never sent.
	if isClaudeProvider(provider) {
		return claudetty.CheckWritable(scrollback).Ready
	}
	if provider == "stub" {
		if strings.Contains(plain, "\u203a") || strings.Contains(plain, "›") {
			return true
		}
	}
	if provider == "commandcode" {
		return strings.TrimSpace(plain) != ""
	}
	for _, marker := range markers {
		if marker != "" && strings.Contains(plain, marker) {
			return true
		}
	}
	lower := strings.ToLower(plain)
	if isCodexProvider(provider) {
		compact := compactBannerText(lower)
		if codexModelLoadingScreen(compact) {
			return false
		}
		// Same gate as checkCodexWritable: MCP boot is not inject-ready.
		// Must run before "codex" + › / Codex › true-returns.
		if codexMCPServersStarting(scrollback) {
			return false
		}
		if strings.Contains(plain, "Codex ›") || strings.Contains(plain, "Codex \u203a") ||
			strings.Contains(plain, "Codex »") || strings.Contains(plain, "Codex \u00bb") {
			return true
		}
		if strings.Contains(lower, "codex") && hasCodexPromptMarker(plain) {
			return true
		}
		if strings.Contains(lower, "codex") && strings.Contains(lower, "ready") {
			return true
		}
		if strings.Contains(compact, "openaicodex") &&
			hasCodexPromptMarker(plain) &&
			(strings.Contains(compact, "writetestsfor@filename") ||
				(strings.Contains(compact, "model:") && strings.Contains(compact, "directory:"))) &&
			!strings.Contains(compact, "bootingmcpserver") &&
			!strings.Contains(compact, "startingmcpservers") {
			return true
		}
		if hasCodexPromptMarker(plain) &&
			strings.Contains(compact, "writetestsfor@filename") &&
			strings.Contains(compact, "gpt-") {
			return true
		}
		return false
	}
	if strings.Contains(plain, "Grok ›") || strings.Contains(plain, "Grok \u203a") {
		return true
	}
	if strings.Contains(lower, "grok") && strings.Contains(plain, "›") {
		return true
	}
	if strings.Contains(lower, "grok build") {
		return true
	}
	return false
}

func codexModelLoadingScreen(compact string) bool {
	return strings.Contains(compact, "openaicodex") &&
		strings.Contains(compact, "model:loading") &&
		strings.Contains(compact, "/modeltochange")
}

// codexMCPServersStarting reports live MCP-boot chrome (not "MCP startup incomplete").
func codexMCPServersStarting(scrollback []byte) bool {
	plain := stripPlain(scrollback)
	lower := strings.ToLower(plain)
	compact := compactBannerText(lower)
	return strings.Contains(compact, "startingmcpservers") ||
		strings.Contains(compact, "bootingmcpserver") ||
		strings.Contains(lower, "starting mcp") ||
		strings.Contains(lower, "booting mcp")
}

func codexTrustPromptDetected(scrollback []byte, provider string) bool {
	if isClaudeProvider(provider) {
		return claudeTrustPromptDetected(scrollback)
	}
	if !isCodexProvider(provider) {
		return false
	}
	compact := compactBannerText(strings.ToLower(stripPlain(scrollback)))
	return strings.Contains(compact, "doyoutrustthecontentsofthisdirectory") &&
		strings.Contains(compact, "pressentertocontinue")
}

// claudeTrustPromptDetected reports a Claude Code first-launch dialog that
// swallows typed input.
//
// Unlike Codex there are two reachable dialogs and neither uses Codex's copy:
// the workspace trust check ("Is this a project you trust?") and the
// BypassPermissions warning ("2. Yes, I accept"). Both accept a bare Enter, and
// both leave the composer invisible, so a missed detection parks the session on
// a modal and every later inject lands nowhere.
func claudeTrustPromptDetected(scrollback []byte) bool {
	return claudetty.ClassifyScreen(scrollback) == "modal"
}

func autoExitCodexAfterTurnRemote(ctx context.Context, listenAddr, sessionID, prompt string) {
	promptCompact := compactBannerText(strings.ToLower(prompt))
	if promptCompact == "" {
		return
	}
	minReadyAt := time.Now().Add(2 * time.Second)
	transportTimeoutExitAt := time.Now().Add(10 * time.Second)
	stuckExitAt := time.Now().Add(90 * time.Second)
	var completeSince time.Time
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if time.Now().Before(minReadyAt) {
			continue
		}
		snapshot, err := fetchSnapshotBytes(listenAddr, sessionID)
		if err != nil {
			continue
		}
		if codexTurnCompleteForExit(snapshot, promptCompact) {
			if completeSince.IsZero() {
				completeSince = time.Now()
				continue
			}
			if time.Since(completeSince) >= 10*time.Second {
				_ = ttywatch.InjectInput(listenAddr, sessionID, []byte{0x04})
				return
			}
		} else {
			completeSince = time.Time{}
		}
		if !time.Now().Before(transportTimeoutExitAt) && codexTransportTimedOut(snapshot) {
			_ = ttywatch.InjectInput(listenAddr, sessionID, []byte{0x04})
			return
		}
		if !time.Now().Before(stuckExitAt) {
			_ = ttywatch.InjectInput(listenAddr, sessionID, []byte{0x04})
			return
		}
	}
}

func waitForPersistentTurnRemote(ctx context.Context, listenAddr, sessionID, prompt string, cfg runConfig, extraComplete func() bool) error {
	timeout := 90 * time.Second
	if isCodexProvider(cfg.bannerProvider) || cfg.runnerID == "codex-tty" {
		timeout = 3 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	promptCompact := compactBannerText(strings.ToLower(prompt))
	var completeSince time.Time
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		complete := false
		if cfg.runnerID == "grok-tty" {
			// keep-tty must never treat PTY chrome (composer/footer glyphs) as
			// turn-complete — that cancels DiscoverSession / agentsync early.
			if extraComplete != nil {
				complete = extraComplete()
			}
		} else {
			snapshot, err := fetchSnapshotBytes(listenAddr, sessionID)
			if err == nil {
				complete = persistentTurnComplete(snapshot, prompt, promptCompact, cfg)
			}
			if !complete && extraComplete != nil {
				complete = extraComplete()
			}
		}
		if complete {
			settle := 750 * time.Millisecond
			// Agent-exit completion (codex/commandcode KeepAlive fakes) does not
			// need the scrollback stability window — return quickly so stream-
			// probe ExecTimeout budgets are not burned waiting on a dead child.
			if extraComplete != nil && extraComplete() &&
				(cfg.runnerID == "codex-tty" || cfg.runnerID == "commandcode-tty") {
				settle = 100 * time.Millisecond
			}
			if completeSince.IsZero() {
				completeSince = time.Now()
				continue
			}
			if time.Since(completeSince) >= settle {
				return nil
			}
			continue
		}
		completeSince = time.Time{}
	}
}

func persistentTurnComplete(scrollback []byte, prompt, promptCompact string, cfg runConfig) bool {
	if isCodexProvider(cfg.bannerProvider) || cfg.runnerID == "codex-tty" {
		if strings.TrimSpace(extractAssistantTextForProvider(scrollback, prompt, cfg.bannerMarkers, cfg.bannerProvider)) != "" {
			return true
		}
		return codexTurnCompleteForExit(scrollback, promptCompact)
	}
	if cfg.runnerID == "commandcode-tty" {
		// commandcode-tty: headless uses -p which exits cleanly.
		// Wait for scrollback content stability rather than text length.
		// The keep-alive serve stays up but we exit the wait loop here.
		captured := strings.TrimSpace(extractAssistantTextForProvider(scrollback, prompt, cfg.bannerMarkers, cfg.bannerProvider))
		return captured != ""
	}
	return strings.TrimSpace(extractAssistantTextForProvider(scrollback, prompt, cfg.bannerMarkers, cfg.bannerProvider)) != ""
}

// retryCodexSubmitRemote presses Enter until the prompt is a user message in
// the Codex rollout. Screen glyphs are not the signal: a draft can sit on a
// » composer under a • usage bullet and never match ›+full text.
func retryCodexSubmitRemote(ctx context.Context, listenAddr, sessionID, prompt, codexHome, workspace string, baselines map[string]int64) {
	StartCodexSubmitConfirm(ctx, CodexSubmitConfirmOpts{
		ListenAddr:        listenAddr,
		TerminalSessionID: sessionID,
		Prompt:            prompt,
		Runner:            "codex-tty",
		CodexHome:         codexHome,
		Workspace:         workspace,
		Baselines:         baselines,
	})
}

// shouldRetryCodexSubmit reports whether a submitted Codex prompt needs the
// bounded composer retry. Both --open and non-open launches use this: a real
// Codex TUI can accept the typed prompt while dropping its first Enter.
// NoSubmit intentionally leaves a draft in the composer and must never retry.
func shouldRetryCodexSubmit(runnerID, bannerProvider, prompt string, noSubmit bool) bool {
	return !noSubmit && strings.TrimSpace(prompt) != "" &&
		(isCodexProvider(bannerProvider) || runnerID == "codex-tty")
}

func codexPromptStillInInput(scrollback []byte, promptCompact string) bool {
	plain := stripPlain(scrollback)
	if strings.Contains(plain, "•") {
		return false
	}
	compact := compactBannerText(strings.ToLower(plain))
	if !strings.Contains(compact, "›"+promptCompact) {
		return false
	}
	if codexModelLoadingScreen(compact) {
		return false
	}
	for _, marker := range codexBusyMarkers() {
		if strings.Contains(compact, marker) {
			return false
		}
	}
	return true
}

func codexTurnCompleteForExit(scrollback []byte, promptCompact string) bool {
	rawPlain := stripPlain(scrollback)
	if !strings.Contains(rawPlain, "•") && codexPromptStillInInput(scrollback, promptCompact) {
		return false
	}
	screenPlain := rawPlain
	if !strings.Contains(compactBannerText(strings.ToLower(rawPlain)), promptCompact) &&
		!strings.Contains(compactBannerText(strings.ToLower(screenPlain)), promptCompact) {
		return false
	}
	return codexTurnCompleteText(screenPlain, promptCompact)
}

func codexTurnCompleteText(plain string, promptCompact string) bool {
	compact := compactBannerText(strings.ToLower(plain))
	if !strings.Contains(plain, "›") {
		return false
	}
	for _, marker := range codexBusyMarkers() {
		if strings.Contains(compact, marker) {
			return false
		}
	}
	if codexModelLoadingScreen(compact) {
		return false
	}
	if strings.Contains(compact, "openaicodex") ||
		strings.Contains(compact, "gpt-") {
		return true
	}
	return false
}

func codexBusyMarkers() []string {
	return []string{
		"working",
		"bootingmcpserver",
		"startingmcpservers",
		"runningstophook",
		"esctointerrupt",
		"queuedfollow-upinputs",
	}
}

func codexTransportTimedOut(scrollback []byte) bool {
	plain := stripPlain(scrollback)
	compact := compactBannerText(strings.ToLower(plain))
	return strings.Contains(compact, "requesttimedout") &&
		strings.Contains(compact, "working")
}

func isCodexProvider(provider string) bool {
	return provider == "codex" || provider == "codex-tty"
}

// isClaudeProvider reports the claude-tty banner provider registered for the
// claude runner.
func isClaudeProvider(provider string) bool {
	return provider == "claude" || provider == "claude-tty"
}

func compactBannerText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\b', '\f', '\n', '\r', '\t', ' ', '`', '\'', '"':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
