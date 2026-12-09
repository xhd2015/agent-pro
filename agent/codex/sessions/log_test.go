package sessions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	dshconsumers "github.com/xhd2015/agent-pro/agent/dsh/consumers"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// writeRollout lays a rollout out where Find expects it and returns its path.
func writeRollout(t *testing.T, home, id, body string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func line(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw) + "\n"
}

func oldGenRollout(t *testing.T, id string) string {
	t.Helper()
	body := line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:05.000Z",
		"type":      "session_meta",
		"payload":   map[string]any{"id": id, "timestamp": "2026-01-02T03:04:05.000Z", "cwd": "/tmp/project"},
	})
	body += line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:06.000Z",
		"type":      "event_msg",
		"payload":   map[string]any{"type": "task_started", "turn_id": "t1"},
	})
	body += line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:06.100Z",
		"type":      "response_item",
		"payload": map[string]any{
			"type": "message", "role": "user",
			"content": []map[string]any{{"type": "input_text", "text": "这个项目是做什么的？"}},
		},
	})
	// The terminal's copy of the same turn: it must not become a second row.
	body += line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:06.200Z",
		"type":      "event_msg",
		"payload":   map[string]any{"type": "user_message", "message": "这个项目是做什么的？"},
	})
	body += line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:07.000Z",
		"type":      "response_item",
		"payload": map[string]any{
			"type": "message", "role": "assistant",
			"content": []map[string]any{{"type": "output_text", "text": "它是一个旅行规划工具。"}},
		},
	})
	body += line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:07.100Z",
		"type":      "response_item",
		"payload":   map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}},
	})
	body += line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:08.000Z",
		"type":      "event_msg",
		"payload":   map[string]any{"type": "thread_name_updated", "thread_name": "travel-map 项目用途"},
	})
	body += line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:09.000Z",
		"type":      "event_msg",
		"payload":   map[string]any{"type": "task_complete", "turn_id": "t1"},
	})
	return body
}

// A rollout is numbered by the reader: the Bus demands a dense sequence and the
// file has none, so the adapter is the only place a sequence can come from.
func TestLogNumbersRowsDensely(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	writeRollout(t, home, id, oldGenRollout(t, id))
	log := NewLog(home, t.TempDir())

	batch, err := log.ReadLog(id, dshReadOptions(0))
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Events) == 0 {
		t.Fatal("no events")
	}
	for i, ev := range batch.Events {
		if ev.Seq != int64(i) {
			t.Fatalf("event %d has seq %d, want %d", i, ev.Seq, i)
		}
	}
	if !batch.Done {
		t.Fatalf("batch not done: %+v", batch)
	}

	// Resuming from the reported boundary continues the same sequence.
	appended := line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:10.000Z",
		"type":      "response_item",
		"payload": map[string]any{
			"type": "message", "role": "user",
			"content": []map[string]any{{"type": "input_text", "text": "第二个问题"}},
		},
	})
	path, err := Find(home, id)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(appended); err != nil {
		t.Fatal(err)
	}
	file.Close()

	next, err := log.ReadLog(id, dshReadOptions(batch.Next))
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Events) != 1 || next.Events[0].Seq != batch.Events[len(batch.Events)-1].Seq+1 {
		t.Fatalf("resumed batch = %+v, want one event at seq %d", next.Events, batch.Events[len(batch.Events)-1].Seq+1)
	}
}

// A record still being written is not consumable: Next must stay before it, and
// the same bytes are read whole once the newline lands.
func TestLogDoesNotConsumeATornTail(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	body := oldGenRollout(t, id)
	path := writeRollout(t, home, id, strings.TrimSuffix(body, "\n")[:len(body)-40])
	log := NewLog(home, t.TempDir())

	batch, err := log.ReadLog(id, dshReadOptions(0))
	if err != nil {
		t.Fatal(err)
	}
	if !batch.Torn {
		t.Fatalf("expected a torn tail, got %+v", batch)
	}
	if batch.Done {
		t.Fatal("a torn tail must not report Done")
	}
	for _, ev := range batch.Events {
		if ev.Type == EventTurnEnd {
			t.Fatal("the half-written record was consumed")
		}
	}

	// Finish the record: the same cursor now reads it once.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	file.WriteString("}\n")
	file.Close()

	if _, err := log.ReadLog(id, dshReadOptions(batch.Next)); err != nil {
		t.Fatal(err)
	}
}

// An unwatched type still occupies its sequence slot; only its payload is
// dropped. Dropping the event itself would open a gap the Bus reads as a
// rewritten artifact.
func TestLogKeepsUnwatchedRowsInTheSequence(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	writeRollout(t, home, id, oldGenRollout(t, id))
	log := NewLog(home, t.TempDir())

	opts := dshReadOptions(0)
	opts.Interest = func(typ string) bool { return typ == EventUserMessage }
	batch, err := log.ReadLog(id, opts)
	if err != nil {
		t.Fatal(err)
	}
	var users, others int
	for i, ev := range batch.Events {
		if ev.Seq != int64(i) {
			t.Fatalf("gap at %d: seq %d", i, ev.Seq)
		}
		if ev.Type == EventUserMessage {
			users++
			if len(ev.Data) == 0 {
				t.Fatal("a watched type lost its payload")
			}
			continue
		}
		others++
		if len(ev.Data) != 0 {
			t.Fatalf("%s kept a payload nobody watches", ev.Type)
		}
	}
	if users != 1 || others == 0 {
		t.Fatalf("users=%d others=%d", users, others)
	}
}

// A cursor this side did not hand out cannot be continued: rewinding is the only
// answer that does not misnumber the rows after it.
func TestLogRewindsAnUnknownCursor(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	writeRollout(t, home, id, oldGenRollout(t, id))
	log := NewLog(home, t.TempDir())

	batch, err := log.ReadLog(id, dshReadOptions(0))
	if err != nil {
		t.Fatal(err)
	}
	if batch.Next <= 1 {
		t.Fatalf("next = %d", batch.Next)
	}
	// Half way into the first record: no boundary lives there.
	fresh := NewLog(home, t.TempDir())
	rewound, err := fresh.ReadLog(id, dshReadOptions(batch.Next-3))
	if err != nil {
		t.Fatal(err)
	}
	if !rewound.Rewound {
		t.Fatalf("expected Rewound, got %+v", rewound)
	}
}

// The whole point of the adapter: the shared fold set runs over it unchanged.
func TestLogFoldsWithTheSharedConsumers(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	writeRollout(t, home, id, oldGenRollout(t, id))
	log := NewLog(home, t.TempDir())

	bus, err := dshconsumers.New(log, dshconsumers.Options{
		Dir:        t.TempDir(),
		Consumers:  dshconsumers.Defaults(),
		MaxBatches: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := bus.Sync(id)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Fresh {
		t.Fatalf("snapshot is not fresh: %+v", snap)
	}
	if title := snap.Title(); title != "travel-map 项目用途" {
		t.Fatalf("title = %q", title)
	}

	var outcome dshconsumers.OutcomeState
	if !snap.Value(dshconsumers.OutcomeID, &outcome) {
		t.Fatal("no outcome fold")
	}
	if outcome.Running {
		t.Fatalf("turn still running: %+v", outcome)
	}
	if outcome.Last != dshconsumers.OutcomeCompleted {
		t.Fatalf("last = %q", outcome.Last)
	}

	var stats dshconsumers.StatsState
	if !snap.Value(dshconsumers.StatsID, &stats) {
		t.Fatal("no stats fold")
	}
	if stats.Turns != 1 {
		t.Fatalf("turns = %d, want 1 (one user row, not the terminal's echo)", stats.Turns)
	}
}

// A turn that was interrupted is an aborted turn, not a running one and not a
// silent idle.
func TestLogReportsAnInterruptedTurnAsAborted(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	body := oldGenRollout(t, id)
	body = strings.Replace(body, `"task_complete"`, `"turn_aborted"`, 1)
	writeRollout(t, home, id, body)
	log := NewLog(home, t.TempDir())

	bus, err := dshconsumers.New(log, dshconsumers.Options{Dir: t.TempDir(), Consumers: dshconsumers.Defaults()})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := bus.Sync(id)
	if err != nil {
		t.Fatal(err)
	}
	var outcome dshconsumers.OutcomeState
	if !snap.Value(dshconsumers.OutcomeID, &outcome) {
		t.Fatal("no outcome fold")
	}
	if outcome.Running || outcome.Last != dshconsumers.OutcomeAborted {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestTranslateRowKeepsTheHarnessPreambleOut(t *testing.T) {
	developer := `{"type":"response_item","payload":{"type":"message","role":"developer",
		"content":[{"type":"input_text","text":"<permissions instructions> sandbox"}]}}`
	typ, _, _, ok := TranslateRow([]byte(developer))
	if !ok || typ != EventOther {
		t.Fatalf("developer row = %q ok=%v, want %s", typ, ok, EventOther)
	}

	env := `{"type":"response_item","payload":{"type":"message","role":"user",
		"content":[{"type":"input_text","text":"<environment_context>\n  <cwd>/tmp</cwd>"}]}}`
	if typ, _, _, _ := TranslateRow([]byte(env)); typ != EventOther {
		t.Fatalf("environment row = %q", typ)
	}
}

func dshReadOptions(from int64) dshsessions.ReadLogOptions {
	return dshsessions.ReadLogOptions{From: from}
}
