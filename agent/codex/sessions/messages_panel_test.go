package sessions

import (
	"encoding/json"
	"testing"
)

// These tests all go through Messages(), not TranslateRow().
//
// The pane reads a Codex session through Messages() -> chatTranscript. A row
// added only to the logmap translation is invisible to the panel no matter how
// green its test is, which is what happened to compaction and rollback: their
// tests passed while the panel showed neither.

// writePanelRollout seeds one rollout and answers the home and id Messages needs.
func writePanelRollout(t *testing.T, lines []string) (home, id string) {
	t.Helper()
	home = t.TempDir()
	id = "019d90cc-bc63-7ea0-be7e-9270c519331f"
	body := ""
	for _, line := range lines {
		body += line + "\n"
	}
	writeRollout(t, home, id, body)
	return home, id
}

// A fold is a row in the list: the reader has to see that history was folded,
// and no token count is invented when the rollout keeps none.
func TestMessagesShowsCompaction(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/x","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"hi"}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"event_msg","payload":{"type":"context_compacted"}}`,
		`{"timestamp":"2026-12-08T10:00:03Z","type":"event_msg","payload":{"type":"agent_message","message":"done","phase":"final"}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, m := range res.Messages {
		kinds = append(kinds, m.Kind)
	}
	want := []string{MessageKindUser, MessageKindCompaction, MessageKindResponse}
	if len(kinds) != len(want) {
		t.Fatalf("kinds=%v want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds=%v want %v", kinds, want)
		}
	}
	if got := res.Messages[1].Text; got != "" {
		t.Fatalf("a rollout keeps no count, so the row invents none: %q", got)
	}
}

// The top-level `compacted` row is the same event in a different envelope.
func TestMessagesShowsTopLevelCompacted(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/x","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"compacted","payload":{}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Kind != MessageKindCompaction {
		t.Fatalf("rows=%+v", res.Messages)
	}
}

// A rollback keeps its own kind all the way to the panel, and carries the count
// rather than a sentence: the sentence is the reader's.
func TestMessagesShowsRollback(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/x","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"hi"}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":1}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 2 || res.Messages[1].Kind != MessageKindRollback {
		t.Fatalf("rows=%+v", res.Messages)
	}
	if res.Messages[1].Turns != 1 {
		t.Fatalf("turns=%d", res.Messages[1].Turns)
	}
	if res.Messages[1].Text != "" {
		t.Fatalf("the sentence belongs to the reader: %q", res.Messages[1].Text)
	}
}

// The route and directory a Codex row shows come from the rollout itself: the
// header carries the provider and cwd, each turn carries the model.
func TestMessagesReportsTheRolloutEnvironment(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/cashout","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"turn_context","payload":{"model":"gpt-5.4","cwd":"/w/cashout"}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"event_msg","payload":{"type":"user_message","message":"hi"}}`,
		`{"timestamp":"2026-12-08T10:00:03Z","type":"turn_context","payload":{"model":"gpt-5.5","cwd":"/w/cashout"}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Provider != "openai" {
		t.Fatalf("provider=%q", res.Provider)
	}
	// The last turn wins: a session that switched model is described by the one it
	// finished on.
	if res.Model != "gpt-5.5" {
		t.Fatalf("model=%q", res.Model)
	}
	if res.CWD != "/w/cashout" {
		t.Fatalf("cwd=%q", res.CWD)
	}
}

// The pane's payload carries turns as a number so the surface can word it.
func TestMessagesResultJSONCarriesTurns(t *testing.T) {
	raw, err := json.Marshal(chatMessageJSON{Kind: MessageKindRollback, Turns: 2, Encrypted: false})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["turns"] != float64(2) {
		t.Fatalf("payload=%s", raw)
	}
}

// A modern rollout writes every chat row twice: response_item/message for the
// model and event_msg for the terminal. The pane must draw one row per message
// and read the response_item copy, which carries the model's own text.
func TestMessagesPairedChannelsEmitOneRowPerMessage(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/x","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"timestamp":"2026-12-08T10:00:01.100Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"event_msg","payload":{"type":"agent_message","message":"done","phase":"final"}}`,
		`{"timestamp":"2026-12-08T10:00:02.100Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	kinds := chatKinds(res)
	want := []string{MessageKindUser, MessageKindResponse}
	if len(kinds) != len(want) || kinds[0] != want[0] || kinds[1] != want[1] {
		t.Fatalf("kinds=%v want %v", kinds, want)
	}
	if res.Messages[0].Text != "hello" || res.Messages[1].Text != "done" {
		t.Fatalf("rows=%+v", res.Messages)
	}
}

// The copies can differ (response_item carries an image marker the terminal
// copy drops). The response_item copy wins, and the event copy does not add a
// second row.
func TestMessagesPairedChannelsPreferResponseItemText(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/x","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"look at this\n <image>  </image>"}]}}`,
		`{"timestamp":"2026-12-08T10:00:01.100Z","type":"event_msg","payload":{"type":"user_message","message":"look at this"}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Kind != MessageKindUser {
		t.Fatalf("rows=%+v", res.Messages)
	}
	if res.Messages[0].Text != "look at this\n <image>  </image>" {
		t.Fatalf("text=%q", res.Messages[0].Text)
	}
}

// A legacy rollout has only the terminal channel. A harness-only response_item
// (environment_context) must not suppress the real event_msg user message.
func TestMessagesLegacyEventChannelStillReadsAfterPreambleResponseItem(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/x","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\n  <cwd>/w/x</cwd>\n</environment_context>"}]}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"event_msg","payload":{"type":"user_message","message":"legacy question"}}`,
		`{"timestamp":"2026-12-08T10:00:03Z","type":"event_msg","payload":{"type":"agent_message","message":"legacy answer","phase":"final"}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	kinds := chatKinds(res)
	want := []string{MessageKindUser, MessageKindResponse}
	if len(kinds) != len(want) {
		t.Fatalf("kinds=%v want %v", kinds, want)
	}
	if res.Messages[0].Text != "legacy question" || res.Messages[1].Text != "legacy answer" {
		t.Fatalf("rows=%+v", res.Messages)
	}
}

// Compaction and rollback live only on event_msg, so selecting the response_item
// channel for chat must not hide them.
func TestMessagesPairedChannelsKeepCompactionAndRollback(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/x","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"timestamp":"2026-12-08T10:00:01.100Z","type":"event_msg","payload":{"type":"user_message","message":"hello"}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"event_msg","payload":{"type":"context_compacted"}}`,
		`{"timestamp":"2026-12-08T10:00:03Z","type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":1}}`,
		`{"timestamp":"2026-12-08T10:00:04Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}`,
		`{"timestamp":"2026-12-08T10:00:04.100Z","type":"event_msg","payload":{"type":"agent_message","message":"done","phase":"final"}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	kinds := chatKinds(res)
	want := []string{MessageKindUser, MessageKindCompaction, MessageKindRollback, MessageKindResponse}
	if len(kinds) != len(want) {
		t.Fatalf("kinds=%v want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds=%v want %v", kinds, want)
		}
	}
}

func chatKinds(res *MessagesResult) []string {
	kinds := make([]string, 0, len(res.Messages))
	for _, m := range res.Messages {
		kinds = append(kinds, m.Kind)
	}
	return kinds
}

// One fold written twice is one card.
//
// Codex records a fold in two envelopes -- a top-level `compacted` row and an
// event_msg/context_compacted -- milliseconds apart. Reading both drew two
// compaction cards for one compression; 90 of 145 rollouts on this machine carry
// both spellings, so this was the common case and not an edge.
func TestMessagesDrawsOneRowForOneFoldWrittenTwice(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/x","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"timestamp":"2026-12-08T10:00:02.783Z","type":"compacted","payload":{"message":"","compaction_response_id":""}}`,
		`{"timestamp":"2026-12-08T10:00:02.786Z","type":"event_msg","payload":{"type":"context_compacted"}}`,
		`{"timestamp":"2026-12-08T10:00:03Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	kinds := chatKinds(res)
	want := []string{MessageKindUser, MessageKindCompaction, MessageKindResponse}
	if len(kinds) != len(want) {
		t.Fatalf("one fold, one row: kinds=%v want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds=%v want %v", kinds, want)
		}
	}
}

// A rollout that carries only the event_msg spelling still shows its fold: the
// two envelopes are one event, but neither is guaranteed to be there.
func TestMessagesKeepsAFoldOnlyTheEventMsgSpellingRecords(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/x","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"event_msg","payload":{"type":"context_compacted"}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Kind != MessageKindCompaction {
		t.Fatalf("a fold with only one spelling must still show: %+v", res.Messages)
	}
}

// The summary the fold recorded rides the row. It is the only place a reader can
// reach it: the Messages tab reads a row's text, and a rollout's summary has no
// other surface. A fold that recorded none says so by carrying nothing.
func TestMessagesCarriesTheFoldSummaryAndItsIdentity(t *testing.T) {
	home, id := writePanelRollout(t, []string{
		`{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/w/x","model_provider":"openai"}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"compacted","payload":{"message":"Another model solved this. It kept the parser fix.","compaction_response_id":"resp_abc"}}`,
		`{"timestamp":"2026-12-08T10:00:09Z","type":"compacted","payload":{"message":"","compaction_response_id":""}}`,
	})
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 2 {
		t.Fatalf("rows=%d want two folds", len(res.Messages))
	}
	first := res.Messages[0]
	if first.Text != "Another model solved this. It kept the parser fix." {
		t.Fatalf("the fold's summary is the only text it has: %q", first.Text)
	}
	// The id is what lets the row be addressed at all; a fold that recorded none
	// keeps an empty ref rather than inventing one.
	if first.Ref != "resp_abc" {
		t.Fatalf("ref=%q", first.Ref)
	}
	if res.Messages[1].Ref != "" || res.Messages[1].Text != "" {
		t.Fatalf("a fold with no recorded identity invents none: %+v", res.Messages[1])
	}
}
