package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestRegularCrashMidTurnSettlesFailedAndNextSendRecovers(t *testing.T) {
	t.Setenv("CLAUDE_FAKE_SCENARIO", "crash")
	a, work, _ := newFakeClaudeAdapter(t, Options{})
	ctx := context.Background()
	created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{SessionID: "fake-crash", Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Send(ctx, created.SessionID, sessiondata.Prompt{Text: "crash now", RequestID: "crash-1"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "crashed turn to settle failed", func() bool {
		snap, err := a.Activity(ctx, created.SessionID)
		return err == nil && !snap.Live && snap.Outcome == "failed"
	})
	waitFor(t, 5*time.Second, "crash settlement cursor", func() bool {
		page, err := a.Settlements(ctx, sessiondata.SettlementQuery{})
		if err != nil {
			return false
		}
		for _, c := range page.Cursors {
			if c.SessionID == created.SessionID {
				return c.Known && c.Last == "failed"
			}
		}
		return false
	})
	t.Setenv("CLAUDE_FAKE_SCENARIO", "")
	if _, err := a.Send(ctx, created.SessionID, sessiondata.Prompt{Text: "after crash", RequestID: "after-crash"}); err != nil {
		t.Fatal(err)
	}
	waitCompleted(t, a, created.SessionID)
	pageRows, err := a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if !pageHasText(pageRows, "user", "after crash") || !pageHasText(pageRows, "assistant", "FAKE_REPLY_1") {
		t.Fatalf("recovered transcript = %+v", pageRows.Rows)
	}
}

func TestRegularPartialJSONLineIgnoredAndTurnCompletes(t *testing.T) {
	t.Setenv("CLAUDE_FAKE_SCENARIO", "partialline")
	a, work, _ := newFakeClaudeAdapter(t, Options{})
	created := createFakeSession(t, a, work)
	waitCompleted(t, a, created.SessionID)
	page, err := a.Transcript(context.Background(), created.SessionID, sessiondata.Query{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if !pageHasText(page, "user", "first question") || !pageHasText(page, "assistant", "FAKE_REPLY_1") {
		t.Fatalf("partial-line transcript = %+v", page.Rows)
	}
}

func TestRegularCorruptSettingsRecovers(t *testing.T) {
	home := t.TempDir()
	settingsDir := filepath.Join(home, "agent-pro")
	if err := os.MkdirAll(settingsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(settingsDir, "session-settings.json")
	if err := os.WriteFile(settingsPath, []byte("{not-valid-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := newTestAdapterAt(t, home, Options{})
	ctx := context.Background()
	if err := a.SetModel(ctx, "fake-settings", sessiondata.ModelSelection{Model: "opus"}, sessiondata.ModelOptions{}); err != nil {
		t.Fatalf("SetModel on corrupt settings: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("settings file not repaired as JSON: %v raw=%q", err, raw)
	}
	if stored["fake-settings"].Model != "opus" {
		t.Fatalf("settings = %+v", stored)
	}
}

func TestRegularCorruptTranscriptSkipsMalformedLines(t *testing.T) {
	a := newTestAdapter(t)
	writeClaudeTranscript(t, a.home, "bad-transcript",
		`{"type":"user",`,
		`{"type":"user","uuid":"u-ok","timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"valid user line"}]}}`,
		`{"type":"assistant","uuid":"a-ok","timestamp":"2026-01-01T00:00:02.000Z","message":{"role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"FAKE_OK"}]}}`,
	)
	page, err := a.Transcript(context.Background(), "bad-transcript", sessiondata.Query{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if !pageHasText(page, "user", "valid user line") || !pageHasText(page, "assistant", "FAKE_OK") {
		t.Fatalf("partial transcript = %+v", page.Rows)
	}
}

func TestRegularCompactionCompletedEventIsNotDuplicated(t *testing.T) {
	t.Setenv("CLAUDE_FAKE_SCENARIO", "compaction")
	a, work, _ := newFakeClaudeAdapter(t, Options{})
	ctx := context.Background()
	created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{SessionID: "fake-compact-dup", Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := a.Subscribe(ctx, created.SessionID, sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{
		sessiondata.EventKindCompactionStarted, sessiondata.EventKindCompactionCompleted, sessiondata.EventKindCompactionFailed,
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Unsubscribe(ctx, sub.ID) }()
	if _, err := a.Send(ctx, created.SessionID, sessiondata.Prompt{Text: "compact", RequestID: "compact-dup"}); err != nil {
		t.Fatal(err)
	}
	counts := map[sessiondata.EventKind]int{}
	deadline := time.After(2 * time.Second)
	for counts[sessiondata.EventKindCompactionStarted] == 0 || counts[sessiondata.EventKindCompactionCompleted] == 0 {
		select {
		case ev := <-sub.Events:
			counts[ev.Kind()]++
		case <-deadline:
			t.Fatalf("missing compaction events: %v", counts)
		}
	}
	time.Sleep(350 * time.Millisecond)
	for {
		select {
		case ev := <-sub.Events:
			counts[ev.Kind()]++
		default:
			if counts[sessiondata.EventKindCompactionStarted] != 1 || counts[sessiondata.EventKindCompactionCompleted] != 1 || counts[sessiondata.EventKindCompactionFailed] != 0 {
				t.Fatalf("duplicate or wrong compaction events: %v", counts)
			}
			return
		}
	}
}

func TestRegularSettlementSurvivesAdapterRestart(t *testing.T) {
	a, work, _ := newFakeClaudeAdapter(t, Options{})
	created := createFakeSession(t, a, work)
	waitCompleted(t, a, created.SessionID)
	_ = a.Close()
	a2 := newFakeClaudeAdapterAt(t, a.home, work, Options{})
	page, err := a2.Settlements(context.Background(), sessiondata.SettlementQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range page.Cursors {
		if c.SessionID == created.SessionID {
			if !c.Known || c.Last != "completed" {
				t.Fatalf("restarted settlement = %+v", c)
			}
			return
		}
	}
	t.Fatalf("restarted settlement missing: %+v", page)
}

func TestRegularConcurrentQueueAndSteerRace(t *testing.T) {
	t.Setenv("CLAUDE_FAKE_TURN_DELAY_MS", "700")
	a, work, _ := newFakeClaudeAdapter(t, Options{})
	ctx := context.Background()
	created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{SessionID: "fake-race", Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := a.Subscribe(ctx, created.SessionID, sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{sessiondata.EventKindTurnSettled}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Unsubscribe(ctx, sub.ID) }()
	if _, err := a.Send(ctx, created.SessionID, sessiondata.Prompt{Text: "race first", RequestID: "race-first"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "first turn active", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		s := a.sessions[created.SessionID]
		return s != nil && s.activeTurn() != nil
	})
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for _, msg := range []struct {
		text  string
		steer bool
	}{
		{"race queued 1", false},
		{"race queued 2", false},
		{"race steer", true},
	} {
		wg.Add(1)
		go func(text string, steer bool) {
			defer wg.Done()
			var err error
			if steer {
				_, err = a.SendSteer(ctx, created.SessionID, sessiondata.Prompt{Text: text, RequestID: "race-" + text})
			} else {
				_, err = a.Send(ctx, created.SessionID, sessiondata.Prompt{Text: text, RequestID: "race-" + text})
			}
			errs <- err
		}(msg.text, msg.steer)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, sessiondata.ErrPromptServiceUnavailable) {
			t.Fatalf("concurrent send: %v", err)
		}
	}
	settled := 0
	deadline := time.After(15 * time.Second)
	for settled < 4 {
		select {
		case ev := <-sub.Events:
			if ts, ok := ev.(sessiondata.TurnSettledEvent); ok && ts.Outcome == "completed" {
				settled++
			}
		case <-deadline:
			t.Fatalf("only %d concurrent turns settled", settled)
		}
	}
	waitSessionIdleForTest(t, a, created.SessionID)
	rows, err := a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"race first", "race queued 1", "race queued 2", "race steer"} {
		if !pageHasText(rows, "user", text) {
			t.Fatalf("missing concurrent prompt %q in %+v", text, rows.Rows)
		}
	}
}

func waitSessionIdleForTest(t *testing.T, a *Adapter, sessionID string) {
	t.Helper()
	waitFor(t, 10*time.Second, "idle after concurrent turns", func() bool {
		snap, err := a.Activity(context.Background(), sessionID)
		return err == nil && !snap.Live && snap.Outcome == "completed"
	})
}
