package tty

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Idle and busy chrome captured from a live Claude Code 2.1.198 TUI. Both must
// classify distinctly, or WaitDone and Send disagree about the same screen.
const idleScreen = "\x1b[2m\u2570\u2500\u2500\u2500\u2500\u2574\x1b[0m\n" +
	"\u276f Try \"how do I log an error?\"\n" +
	"? for shortcuts \u00b7 \u2190 for agents"

// bypassIdleScreen is the second idle footer a bypass-mode session renders.
// Captured live; note the words are emitted with cursor moves, so stripping
// ANSI leaves them run together ("bypasspermissionson").
const bypassIdleScreen = "\u276f \x1b[7m \x1b[27m\n" +
	"\u23f5\u23f5\x1b[6Gbypass\x1b[13Gpermissions\x1b[25Gon\x1b[28G(shift+tab\x1b[39Gto\x1b[42Gcycle)" +
	"\x1b[49G\u00b7\x1b[51G\u2190\x1b[53Gfor\x1b[57Gagents\x1b[103G\u25cf\x1b[105Ghigh\x1b[110G\u00b7\x1b[112G/effort"

const busyScreen = "> Reply with exactly: pong\n\u273b Topsy-turvying\u2026\n" +
	"esc to interrupt \u00b7 \u2190 for agents"

func TestClassifyScreenDistinguishesIdleFromBusy(t *testing.T) {
	if got := ClassifyScreen([]byte(idleScreen)); got != "idle" {
		t.Fatalf("idle screen classified as %q", got)
	}
	if got := ClassifyScreen([]byte(busyScreen)); got != "busy" {
		t.Fatalf("busy screen classified as %q", got)
	}
}

// A bypass-mode session renders a different idle footer; misreading it as
// unknown blocks the first inject entirely (found by a live PTY run).
func TestBypassIdleFooterIsWritable(t *testing.T) {
	if got := ClassifyScreen([]byte(bypassIdleScreen)); got != "idle" {
		t.Fatalf("bypass idle classified as %q", got)
	}
	if st := CheckWritable([]byte(bypassIdleScreen)); !st.Ready {
		t.Fatalf("bypass idle not writable: %+v", st)
	}
}

// The real TUI separates footer words with cursor moves, not spaces, so hints
// must match whitespace-compacted text.
func TestBusyMatchesWithoutSpaces(t *testing.T) {
	noSpaces := "\u273bTopsy-turvying\u2026\n\x1b[6Gesctointerrupt"
	if got := ClassifyScreen([]byte(noSpaces)); got != "busy" {
		t.Fatalf("compacted busy text classified as %q", got)
	}
}

func TestCheckWritable(t *testing.T) {
	if st := CheckWritable([]byte(idleScreen)); !st.Ready || st.State != "idle" {
		t.Fatalf("idle not writable: %+v", st)
	}
	if st := CheckWritable([]byte(busyScreen)); st.Ready || st.State != "busy" {
		t.Fatalf("busy reported writable: %+v", st)
	}
	if st := CheckWritable(nil); st.State != "unknown" {
		t.Fatalf("empty scrollback: %+v", st)
	}
}

// The bypass warning is a numbered dialog; treating it as idle would type the
// prompt into the dialog and lose it.
func TestModalIsNotWritable(t *testing.T) {
	modal := "WARNING: Claude Code running in BypassPermissions mode\n" +
		"\u276f 1. No, exit\n  2. Yes, I accept\n" +
		"Enter to confirm \u00b7 Esc to cancel"
	if got := ClassifyScreen([]byte(modal)); got != "modal" {
		t.Fatalf("classified %q", got)
	}
	if st := CheckWritable([]byte(modal)); st.Ready {
		t.Fatal("modal reported writable")
	}
}

// The workspace trust dialog, captured live with its cursor-position escapes.
// Detection must work with those escapes intact: in production the modal is what
// parks a new session, and a miss makes every inject land nowhere.
func TestTrustDialogDetectedWithCursorMoves(t *testing.T) {
	screen := "\x1b[2GQuick\x1b[8Gsafety\x1b[15Gcheck:\x1b[22GIs\x1b[25Gthis\x1b[30Ga\x1b[32Gproject\x1b[40Gyou\x1b[44Gcreated\x1b[52Gor\x1b[55Gone\x1b[59Gyou\x1b[63Gtrust?\n" +
		"\x1b[2G\u276f\x1b[4G1.\x1b[7GYes,\x1b[12GI\x1b[14Gtrust\x1b[20Gthis\x1b[25Gfolder\n" +
		"\x1b[4G2.\x1b[7GNo,\x1b[11Gexit\n" +
		"\x1b[2GEnter\x1b[8Gto\x1b[11Gconfirm\x1b[19G\u00b7\x1b[21GEsc\x1b[25Gto\x1b[28Gcancel"
	if got := ClassifyScreen([]byte(screen)); got != "modal" {
		t.Fatalf("classified %q, want modal", got)
	}
}

// A pending dialog has no composer, so it must stay modal.
func TestPendingModalWithoutComposerStaysModal(t *testing.T) {
	pending := "Quick safety check: Is this a project you created or one you trust?\n" +
		"\u276f 1. Yes, I trust this folder\n  2. No, exit\n" +
		"Enter to confirm \u00b7 Esc to cancel"
	if got := ClassifyScreen([]byte(pending)); got != "modal" {
		t.Fatalf("pending modal classified %q", got)
	}
}

// Once answered, the dialog text stays in the cumulative scrollback. The live
// composer must win, or the session is stuck reporting modal forever and the
// first prompt is never delivered.
func TestAnsweredModalWithComposerIsIdle(t *testing.T) {
	answered := "Quick safety check: Is this a project you created or one you trust?\n" +
		"\u276f 1. Yes, I trust this folder\n  2. No, exit\n" +
		"Enter to confirm \u00b7 Esc to cancel\n" +
		"\u2500\u2500\u2500\u2500\n\u276f \n\u2500\u2500\u2500\u2500\n" +
		" \u23f5\u23f5 bypass permissions on (shift+tab to cycle) \u00b7 \u2190 for agents"
	if got := ClassifyScreen([]byte(answered)); got != "idle" {
		t.Fatalf("answered modal classified %q, want idle", got)
	}
	if st := CheckWritable([]byte(answered)); !st.Ready {
		t.Fatalf("answered modal not writable: %+v", st)
	}
}

func TestStripANSI(t *testing.T) {
	in := "\x1b[38;5;81mhi\x1b[0m \x1b]0;title\x07there"
	if got := stripANSI(in); got != "hi there" {
		t.Fatalf("stripANSI = %q", got)
	}
}

// userPromptLine builds a transcript record shaped like Claude Code's own.
func writeTranscript(t *testing.T, dir, sessionID string, lines ...string) string {
	t.Helper()
	proj := filepath.Join(dir, "projects", "-Users-x-work")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(proj, sessionID+".jsonl")
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func userLine(text string) string {
	return `{"type":"user","isSidechain":false,"message":{"role":"user","content":"` + text + `"}}`
}

func TestPromptLandedRequiresTheTranscript(t *testing.T) {
	home := t.TempDir()
	const sids = "11111111-2222-3333-4444-555555555555"
	// Before the first Enter no transcript exists at all — the exact state a
	// dropped Enter leaves behind.
	if PromptLanded(home, sids, "Reply with exactly: pong") {
		t.Fatal("claimed landed with no transcript")
	}
	writeTranscript(t, home, sids, userLine("Reply with exactly: pong"))
	if !PromptLanded(home, sids, "Reply with exactly: pong") {
		t.Fatal("did not detect the recorded prompt")
	}
	if PromptLanded(home, sids, "a different prompt") {
		t.Fatal("matched an unrelated prompt")
	}
}

// A subagent record is not a user submit, so it must not satisfy the check.
func TestPromptLandedIgnoresSidechainAndToolResults(t *testing.T) {
	home := t.TempDir()
	const sid = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	writeTranscript(t, home, sid,
		`{"type":"user","isSidechain":true,"message":{"role":"user","content":"Reply with exactly: pong"}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"x"}]}}`,
	)
	if PromptLanded(home, sid, "Reply with exactly: pong") {
		t.Fatal("sidechain record satisfied the submit check")
	}
}

// A half-flushed trailing line must not panic or read as landed.
func TestPromptLandedToleratesPartialTrailingLine(t *testing.T) {
	home := t.TempDir()
	const sid = "99999999-8888-7777-6666-555555555555"
	writeTranscript(t, home, sid, userLine("first"), `{"type":"user","message":{"role":"us`)
	if !PromptLanded(home, sid, "first") {
		t.Fatal("complete line before the partial one was not read")
	}
	if PromptLanded(home, sid, "us") {
		t.Fatal("partial line was treated as landed")
	}
}

func TestRunSubmitLoopRetriesUntilLanded(t *testing.T) {
	landed := false
	enters := 0
	runSubmitLoop(context.Background(), submitLoop{
		interval: time.Millisecond,
		budget:   time.Second,
		after:    func(time.Duration) <-chan time.Time { return immediate() },
		landed:   func() bool { return landed },
		enter: func() error {
			enters++
			if enters == 2 {
				landed = true
			}
			return nil
		},
	})
	if enters != 2 {
		t.Fatalf("enters = %d, want 2", enters)
	}
}

// If the prompt is already recorded, no Enter may be sent: a stray Enter would
// submit whatever is in the composer next.
func TestRunSubmitLoopNoEnterWhenAlreadyLanded(t *testing.T) {
	enters := 0
	runSubmitLoop(context.Background(), submitLoop{
		interval: time.Millisecond,
		budget:   time.Second,
		after:    func(time.Duration) <-chan time.Time { return immediate() },
		landed:   func() bool { return true },
		enter:    func() error { enters++; return nil },
	})
	if enters != 0 {
		t.Fatalf("enters = %d, want 0", enters)
	}
}

func TestRunSubmitLoopStopsOnEnterError(t *testing.T) {
	enters := 0
	runSubmitLoop(context.Background(), submitLoop{
		interval: time.Millisecond,
		budget:   time.Second,
		after:    func(time.Duration) <-chan time.Time { return immediate() },
		landed:   func() bool { return false },
		enter:    func() error { enters++; return context.Canceled },
	})
	if enters != 1 {
		t.Fatalf("enters = %d, want 1", enters)
	}
}

// The budget bounds a permanently stuck composer.
func TestRunSubmitLoopRespectsBudget(t *testing.T) {
	enters := 0
	start := time.Now()
	runSubmitLoop(context.Background(), submitLoop{
		interval: time.Millisecond,
		budget:   20 * time.Millisecond,
		after:    func(time.Duration) <-chan time.Time { return afterMinute() },
		landed:   func() bool { return false },
		enter:    func() error { enters++; return nil },
	})
	if enters == 0 {
		t.Fatal("never retried before the budget elapsed")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("budget did not bound the loop: %s", elapsed)
	}
}

func TestTextOverlap(t *testing.T) {
	if got := TextOverlap("hello world", "hello world"); got != 1 {
		t.Fatalf("identical = %v", got)
	}
	if got := TextOverlap("hello world", "hello world\n"); got < SubmitOverlapMin {
		t.Fatalf("trailing newline = %v", got)
	}
	if got := TextOverlap("hello", "completely different"); got >= SubmitOverlapMin {
		t.Fatalf("unrelated = %v", got)
	}
}

// helpers ------------------------------------------------------------------

// immediate yields a ready channel without sleeping, so the loop's interval
// does not slow the test.
func immediate() <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.Now()
	return ch
}

// afterMinute advances the clock by a minute per tick for budget tests.
func afterMinute() <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.Now().Add(time.Minute)
	return ch
}
