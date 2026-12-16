package consumers

import "testing"

func chatContextOf(t *testing.T, f *logFixture, body string) Snapshot {
	t.Helper()
	f.plain("session-context", body)
	bus := f.bus(Options{Consumers: []Consumer{ChatContext()}})
	snapshot, err := bus.Sync("session-context")
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	return snapshot
}

// The context fold keeps the directory and route a session's own rows record:
// the header names the directory and provider, each turn's context row the
// model it ran on, and the newest turn wins.
func TestChatContextFoldKeepsDirectoryProviderAndModel(t *testing.T) {
	f := newFixture(t)
	body := headerAt("session-context", 3) +
		row("session/header", 1, `{"cwd":"/work/a","provider":"custom","startedAt":20}`) +
		row("request/context", 2, `{"header":{"cwd":"/work/a","config":{"model":"m1","reasoningEffort":"high"}}}`) +
		row("request/context", 3, `{"header":{"cwd":"/work/b","config":{"model":"m2","reasoningEffort":"low"}}}`)
	snapshot := chatContextOf(t, f, body)
	state := snapshot.ChatContext()
	if state.CWD != "/work/b" || state.Provider != "custom" || state.Model != "m2" || state.Effort != "low" {
		t.Fatalf("chatContext = %+v", state)
	}
}

func TestChatContextFoldWithoutRowsIsEmpty(t *testing.T) {
	f := newFixture(t)
	snapshot := chatContextOf(t, f, headerAt("session-context", 3))
	if state := snapshot.ChatContext(); state.CWD != "" || state.Provider != "" || state.Model != "" {
		t.Fatalf("empty log answered a chatContext: %+v", state)
	}
}
