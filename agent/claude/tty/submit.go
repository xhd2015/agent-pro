package tty

import (
	"context"
	"os"
	"strings"
	"time"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/internal/submitconfirm"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// Submit confirmation constants.
//
// The interval is generous enough that a slow flush of the first prompt is not
// mistaken for a dropped Enter, and the budget caps how long a genuinely stuck
// composer is retried before the caller moves on.
const (
	// SubmitConfirmInterval is the pause before the first extra Enter and
	// between later ones.
	SubmitConfirmInterval = submitconfirm.Interval
	// SubmitConfirmBudget caps how long a dropped Enter is retried.
	SubmitConfirmBudget = submitconfirm.Budget
	// SubmitOverlapMin is the agreed "mostly the same" bar. Claude Code stores
	// the prompt verbatim today, but a slash-command or workspace wrapper can
	// still decorate it, so the comparison stays tolerant.
	SubmitOverlapMin = 0.80
)

// SubmitConfirmOpts drives a transcript-backed Enter retry.
type SubmitConfirmOpts struct {
	// ListenAddr and TerminalSessionID address the live PTY.
	ListenAddr        string
	TerminalSessionID string
	// Prompt is the text that was typed.
	Prompt string
	// ConfigHome is the Claude Code config home holding the transcript.
	ConfigHome string
	// SessionID is the conversation whose transcript proves the submit. It is
	// required: without it there is nothing to poll, so the check is skipped
	// rather than guessing at the newest transcript.
	SessionID string
	// Baseline identifies the transcript suffix to check. Capture it before
	// injecting so neither historical messages nor a fast flush are missed.
	Baseline TranscriptBaseline
	// Interval and Budget default to the shared retry policy.
	Interval, Budget time.Duration
	// Enter injects a bare Enter. nil uses ttywatch.SendMessage on the address
	// above. Tests replace it.
	Enter func() error
}

// PromptLanded reports whether prompt already appears as a user record in the
// session's transcript. A missing transcript is simply "not yet".
func PromptLanded(configHome, sessionID, prompt string) bool {
	return promptLanded(configHome, sessionID, prompt, TranscriptBaseline{})
}

// TranscriptBaseline is a pre-injection snapshot for one Claude conversation.
type TranscriptBaseline struct {
	path string
	size int64
}

// CaptureTranscriptBaseline records the current end of this session's JSONL.
func CaptureTranscriptBaseline(configHome, sessionID string) TranscriptBaseline {
	if path, found := claudesessions.TranscriptPath(configHome, sessionID); found {
		if info, err := os.Stat(path); err == nil {
			return TranscriptBaseline{path: path, size: info.Size()}
		}
	}
	return TranscriptBaseline{}
}

func promptLanded(configHome, sessionID, prompt string, baseline TranscriptBaseline) bool {
	prompt = PreparedPrompt(prompt)
	if prompt == "" {
		return false
	}
	path := baseline.path
	if path == "" {
		var found bool
		if path, found = claudesessions.TranscriptPath(configHome, sessionID); !found {
			return false
		}
	}
	prompts, _ := claudesessions.UserPromptsAfter(path, baseline.size)
	// A partially written trailing line is not a failure: the records read so
	// far are still valid evidence, and the next poll rereads the file.
	for _, have := range prompts {
		if TextOverlap(prompt, have) >= SubmitOverlapMin {
			return true
		}
	}
	return false
}

// Landed checks this attempt's transcript suffix, not older matching prompts.
func (o SubmitConfirmOpts) Landed() bool {
	return promptLanded(o.ConfigHome, o.SessionID, o.Prompt, o.Baseline)
}

// StartSubmitConfirm reports whether the prompt was recorded within the budget,
// sending at most one bare Enter per interval until then.
//
// A NoSubmit caller must not start it: nothing was submitted, so there is
// nothing to confirm.
func StartSubmitConfirm(ctx context.Context, opts SubmitConfirmOpts) bool {
	opts.Prompt = PreparedPrompt(opts.Prompt)
	if opts.Prompt == "" || strings.TrimSpace(opts.ListenAddr) == "" ||
		strings.TrimSpace(opts.TerminalSessionID) == "" || strings.TrimSpace(opts.SessionID) == "" {
		return false
	}
	enter := opts.Enter
	if enter == nil {
		enter = func() error {
			return ttywatch.SendMessage(opts.ListenAddr, opts.TerminalSessionID, "", true)
		}
	}
	return submitconfirm.Run(ctx, submitconfirm.Loop{
		Interval: opts.Interval,
		Budget:   opts.Budget,
		Landed:   opts.Landed,
		Enter:    enter,
	})
}

// TextOverlap is 1 for identical texts and 1-edits/max(len) otherwise. A saved
// copy that merely wraps or extends the sent prompt scores
// len(shorter)/len(longer).
func TextOverlap(sent, saved string) float64 {
	sent = normalizeSubmitText(sent)
	saved = normalizeSubmitText(saved)
	if sent == "" || saved == "" {
		return 0
	}
	if sent == saved {
		return 1
	}
	sr := []rune(sent)
	vr := []rune(saved)
	if strings.Contains(saved, sent) || strings.Contains(sent, saved) {
		return float64(min(len(sr), len(vr))) / float64(max(len(sr), len(vr)))
	}
	dist := runeEditDistance(sr, vr)
	return 1 - float64(dist)/float64(max(len(sr), len(vr)))
}

func normalizeSubmitText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
}

func runeEditDistance(a, b []rune) int {
	if len(a) < len(b) {
		a, b = b, a
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
