package sessions

import (
	"os"
	"path/filepath"
	"testing"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

func TestLogReadsDenseSeqFromCheckpoints(t *testing.T) {
	lines := []string{
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z"}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:02.000Z"}`,
		`{"type":"user","uuid":"u2","timestamp":"2026-01-01T00:00:03.000Z"}`,
		`{"type":"assistant","uuid":"a2","timestamp":"2026-01-01T00:00:04.000Z"}`,
	}
	home, path := writeTestTranscript(t, "s1", lines...)
	log := NewLog(home)
	ref, err := log.StatLog("s1")
	if err != nil {
		t.Fatal(err)
	}
	if ref.Path != path || ref.Encoding != "jsonl" || ref.FormatVersion != 1 || ref.Size <= 0 {
		t.Fatalf("ref = %+v", ref)
	}
	first, err := log.ReadLog("s1", dshsessions.ReadLogOptions{From: 0, MaxEvents: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 2 || first.Events[0].Seq != 0 || first.Events[1].Seq != 1 {
		t.Fatalf("first events = %+v", first.Events)
	}
	if !first.More || first.Done || first.Next <= 0 {
		t.Fatalf("first batch = %+v", first)
	}
	if first.Events[0].Type != "claude/user" || first.Events[0].Time != 1767225601000 {
		t.Fatalf("event0 = %+v", first.Events[0])
	}
	second, err := log.ReadLog("s1", dshsessions.ReadLogOptions{From: first.Next, MaxEvents: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Events) != 2 || second.Events[0].Seq != 2 || second.Events[1].Seq != 3 {
		t.Fatalf("second events = %+v", second.Events)
	}
	if !second.Done || second.More || second.Next != ref.Size {
		t.Fatalf("second batch = %+v", second)
	}
	if rewound, err := log.ReadLog("s1", dshsessions.ReadLogOptions{From: 1}); err != nil || !rewound.Rewound {
		t.Fatalf("foreign cursor: %+v %v", rewound, err)
	}
}

func TestLogReportsTornTail(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "projects", "-tmp-work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := `{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z"}` + "\n" +
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:02.000Z"}` + "\n" +
		`{"type":"assistant","uuid":"a2"` // still being written, no newline
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	log := NewLog(home)
	batch, err := log.ReadLog("s1", dshsessions.ReadLogOptions{From: 0, MaxEvents: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Events) != 2 || batch.Events[0].Seq != 0 || batch.Events[1].Seq != 1 {
		t.Fatalf("events = %+v", batch.Events)
	}
	if !batch.Torn || batch.Done || batch.More {
		t.Fatalf("batch = %+v", batch)
	}
}
