package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// realLogRows is a turn the way a working agent writes one: boundaries and
// request records around the prompt, injections between the prompt and the
// reply, a tool call and its result, then the next turn.
var realLogRows = []string{
	`{"type":"turn/start","seq":0,"time":1700000000,"data":{"turn":1}}`,
	`{"type":"request/header","seq":1,"time":1700000001,"data":{}}`,
	`{"type":"request/context","seq":2,"time":1700000002,"data":{}}`,
	`{"type":"user/message","seq":3,"time":1700000003,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"withdraw me"}]}}`,
	`{"type":"user/message","seq":4,"time":1700000004,"data":{"source":{"kind":"runtime-context"},"content":[{"type":"text","text":"time is 17:00"}]}}`,
	`{"type":"user/message","seq":5,"time":1700000005,"data":{"source":{"kind":"skill-catalog"},"content":[{"type":"text","text":"skills"}]}}`,
	`{"type":"assistant/message","seq":6,"time":1700000006,"data":{"message":{"content":[{"type":"text","text":"answer"}]}}}`,
	`{"type":"tool/call","seq":7,"time":1700000007,"data":{"turn":1,"step":1,"callId":"c1","name":"read","arguments":"{}"}}`,
	`{"type":"tool/result","seq":8,"time":1700000008,"data":{"message":{"content":[{"type":"text","text":"tool output"}]}}}`,
	`{"type":"session/title","seq":9,"time":1700000009,"data":{"title":"chat"}}`,
	`{"type":"step/end","seq":10,"time":1700000010,"data":{"turn":1,"step":1}}`,
	`{"type":"turn/end","seq":11,"time":1700000011,"data":{"turn":1}}`,
	`{"type":"user/message","seq":12,"time":1700000012,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"keep me"}]}}`,
	`{"type":"assistant/message","seq":13,"time":1700000013,"data":{"message":{"content":[{"type":"text","text":"kept answer"}]}}}`,
}

// seedLog writes one session log and returns the home it lives in.
func seedLog(t *testing.T, id string, rows []string) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, "sessions", "project", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	header := `{"type":"session","version":4,"id":"` + id + `","createdAt":1700000000,"isSeeded":false,"delegationDepth":0}`
	body := header + "\n"
	for _, row := range rows {
		body += row + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return home
}

// ReadLog's Interest decides which rows carry decoded Data; it does not hide the
// others. That is the trap the segment walker must not fall into, and this test
// pins it against the fixture the walker is exercised with.
func TestWithdrawLogReadReturnsNonMessageEvents(t *testing.T) {
	home := seedLog(t, "session-withdraw-log", realLogRows)
	store, err := dshsessions.NewStore(dshsessions.Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	batch, err := store.ReadLog("session-withdraw-log", dshsessions.ReadLogOptions{
		From: 0, Interest: withdrawEventType, MaxEvents: 500,
	})
	if err != nil {
		t.Fatal(err)
	}
	types := make([]string, 0, len(batch.Events))
	for _, event := range batch.Events {
		types = append(types, event.Type)
	}
	for _, want := range []string{"turn/start", "request/header", "request/context", "tool/call", "session/title", "turn/end"} {
		found := false
		for _, typ := range types {
			if typ == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("ReadLog did not return %q; types = %v", want, types)
		}
	}
}

// The segment is the prompt and the turn it opened: the injections that framed
// it stay, the tool call stays inside the assistant message that carried it, and
// the walk stops at the next human prompt.
func TestWithdrawSegmentStopsAtTheNextPrompt(t *testing.T) {
	home := seedLog(t, "session-withdraw-real", realLogRows)
	adapter := &Adapter{src: sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: home}}
	plan, err := adapter.PlanWithdrawal(context.Background(), "session-withdraw-real", 3)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	want := []int64{3, 6, 8}
	if len(plan.Withdrawn) != len(want) {
		t.Fatalf("withdrawn = %v, want %v", plan.Withdrawn, want)
	}
	for i, seq := range want {
		if plan.Withdrawn[i] != seq {
			t.Fatalf("withdrawn = %v, want %v", plan.Withdrawn, want)
		}
	}
}

// A row that is not a human prompt cannot start a segment: withdrawing an answer
// would leave the model replying to nothing.
func TestWithdrawSegmentRefusesAnAssistantRow(t *testing.T) {
	home := seedLog(t, "session-withdraw-assistant", realLogRows)
	adapter := &Adapter{src: sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: home}}
	if _, err := adapter.PlanWithdrawal(context.Background(), "session-withdraw-assistant", 6); !errors.Is(err, sessiondata.ErrWithdrawNotUserMessage) {
		t.Fatalf("err = %v, want ErrWithdrawNotUserMessage", err)
	}
}
