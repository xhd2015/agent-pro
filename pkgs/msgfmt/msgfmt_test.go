package msgfmt

import "testing"

func TestFormatLine_TimeBracket(t *testing.T) {
	got := formatLine(Message{
		ID:     "m1",
		Sender: "alice@example.com",
		Time:   "2026-12-25T18:09:22+08:00",
		Text:   "hello",
	})
	want := "message_id=m1  [2026-12-25T18:09:22+08:00] [alice@example.com] : hello"
	if got != want {
		t.Fatalf("formatLine with Time = %q, want %q", got, want)
	}
}

func TestFormatLine_NoTimeKeepsOldShape(t *testing.T) {
	got := formatLine(Message{ID: "m1", Sender: "alice@example.com", Text: "hello"})
	want := "message_id=m1  [alice@example.com] : hello"
	if got != want {
		t.Fatalf("formatLine without Time = %q, want %q", got, want)
	}
}

func TestFormat_TimeInBlock(t *testing.T) {
	msgs := []Message{
		{ID: "m1", Sender: "alice@example.com", Time: "2026-12-25T17:58:11+08:00", Text: "hi"},
		{ID: "m2", Sender: "bob@example.com", Text: "no time"},
	}
	got := Format(msgs, Options{})
	want := "Chat history (showing all 2 of 2):\n" +
		"message_id=m1  [2026-12-25T17:58:11+08:00] [alice@example.com] : hi\n" +
		"message_id=m2  [bob@example.com] : no time\n"
	if got != want {
		t.Fatalf("Format = %q, want %q", got, want)
	}
}
