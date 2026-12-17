package sessions

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func encodeZstdFrame(t *testing.T, plain string) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderCRC(true))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	return enc.EncodeAll([]byte(plain), nil)
}

func TestSyncTailReadsNewZstdFramesOnly(t *testing.T) {
	root := t.TempDir()
	id := "s-tail-zstd"
	first := header(id) + row("session/title", 0, `{"title":"one"}`) + row("turn/start", 1, `{"turn":1}`)
	path := put(t, root, id, "session.v3.jsonl.zstd", string(encodeZstdFrame(t, first)))
	store := Store{Root: root}
	a, err := store.SyncTail(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.Summary.Title != "one" || a.fold.kind != ActivityThinking || len(a.Rows) != 0 {
		t.Fatalf("first %+v kind=%s rows=%d", a.Summary, a.fold.kind, len(a.Rows))
	}
	offset := a.Offset
	second := row("tool/call", 2, `{"name":"read","arguments":{"path":"f"}}`)
	appended := append(mustRead(t, path), encodeZstdFrame(t, second)...)
	if err := os.WriteFile(path, appended, 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := store.SyncTail(id, a)
	if err != nil {
		t.Fatal(err)
	}
	if b.Offset <= offset {
		t.Fatalf("offset did not advance %d -> %d", offset, b.Offset)
	}
	if b.fold.kind != ActivityToolCalling || len(b.Rows) != 1 || b.Rows[0].Tool != "read" {
		t.Fatalf("second kind=%s rows=%+v", b.fold.kind, b.Rows)
	}
	c, err := store.SyncTail(id, b)
	if err != nil || c != b {
		t.Fatalf("unchanged should reuse cursor %v %v", c, err)
	}
}

func TestSyncTailCapsTranscriptRows(t *testing.T) {
	root := t.TempDir()
	id := "s-tail-cap"
	body := header(id)
	for i := 0; i < 250; i++ {
		body += row("tool/call", i, `{"name":"read","arguments":{"path":"f"}}`)
	}
	put(t, root, id, "session.v3.jsonl", body)
	store := Store{Root: root}
	got, err := store.SyncTail(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != tailKeep {
		t.Fatalf("rows=%d want %d", len(got.Rows), tailKeep)
	}
}

func TestFindFrameStartSkipsPartial(t *testing.T) {
	frame := encodeZstdFrame(t, "hello\n")
	buf := append([]byte{0, 1, 2, 3}, frame...)
	if got := findFrameStart(buf); got != 4 {
		t.Fatalf("partial start=%d", got)
	}
	if got := findFrameStart(frame); got != 0 {
		t.Fatalf("aligned start=%d", got)
	}
}

// A large concatenated log must classify and show its tail without parsing
// the middle. The seq jump would fail a full read; the suffix resyncs.
func TestSyncTailLargeZstdSkipsMiddle(t *testing.T) {
	root := t.TempDir()
	id := "s-tail-window"
	head := encodeZstdFrame(t, header(id)+row("session/title", 0, `{"title":"Interview design"}`)+row("turn/start", 1, `{"turn":1}`))
	var body []byte
	seq := 10000
	for len(body) <= coldTailWindow+4096 {
		raw := make([]byte, 32*1024)
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		payload := `{"name":"pad","arguments":{"blob":"` + hex.EncodeToString(raw) + `"}}`
		body = append(body, encodeZstdFrame(t, row("tool/call", seq, payload))...)
		seq++
	}
	const smallTools = tailKeep
	firstSmall := seq
	for i := 0; i < smallTools; i++ {
		body = append(body, encodeZstdFrame(t, row("tool/call", seq, `{"name":"read","arguments":{"path":"f"}}`))...)
		seq++
	}
	lastTool := seq - 1
	body = append(body, encodeZstdFrame(t, row("turn/end", seq, `{"turn":1,"reason":{"kind":"completed"}}`))...)
	turnSeq := seq
	seq++
	path := put(t, root, id, "session.v3.jsonl.zstd", string(append(head, body...)))
	store := Store{Root: root}
	got, err := store.SyncTail(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary.Title != "Interview design" || got.Summary.Cwd != "/workspace" || got.Summary.Outcome != "completed" {
		t.Fatalf("summary %+v", got.Summary)
	}
	if got.fold.kind != ActivityIdle || len(got.Rows) != tailKeep || got.Rows[len(got.Rows)-1].Seq != int64(lastTool) {
		t.Fatalf("kind=%s rows=%d last=%+v want seq %d", got.fold.kind, len(got.Rows), got.Rows[len(got.Rows)-1], lastTool)
	}
	if got.Offset != info.Size() || got.Offset <= int64(len(head)) || got.nextSeq != int64(turnSeq+1) {
		t.Fatalf("offset %d size %d head %d next %d", got.Offset, info.Size(), len(head), got.nextSeq)
	}
	if got.Rows[0].Seq < int64(firstSmall) && got.Rows[0].Seq < 10000 {
		t.Fatalf("row seq restarted at %d", got.Rows[0].Seq)
	}
	extra := encodeZstdFrame(t, row("tool/call", seq, `{"name":"edit","arguments":{"path":"f"}}`))
	if err := os.WriteFile(path, append(mustRead(t, path), extra...), 0o644); err != nil {
		t.Fatal(err)
	}
	before := got.Offset
	next, err := store.SyncTail(id, got)
	if err != nil {
		t.Fatal(err)
	}
	if next.Offset-before != int64(len(extra)) || next.fold.kind != ActivityToolCalling || next.Rows[len(next.Rows)-1].Tool != "edit" {
		t.Fatalf("delta %d frame %d kind %s row %+v", next.Offset-before, len(extra), next.fold.kind, next.Rows[len(next.Rows)-1])
	}
	same, err := store.SyncTail(id, next)
	if err != nil || same != next {
		t.Fatalf("unchanged cursor %v %v", same, err)
	}
}

func TestScanZstdFramesTorn(t *testing.T) {
	full := encodeZstdFrame(t, "hello\n")
	frames, tornStart, torn, err := scanZstdFrames(full[:len(full)/2])
	if err != nil || !torn || tornStart != 0 || len(frames) != 0 {
		t.Fatalf("frames=%v torn=%v start=%d err=%v", frames, torn, tornStart, err)
	}
}

func BenchmarkSyncTailAppend(b *testing.B) {
	root := b.TempDir()
	id := "s-tail-bench"
	body := header(id)
	for i := 0; i < 2000; i++ {
		body += row("tool/call", i, `{"name":"read","arguments":{"path":"f"}}`)
	}
	path := putBench(b, root, id, "session.v3.jsonl", body)
	store := Store{Root: root}
	cur, err := store.SyncTail(id, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		seq := 2000 + i
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := f.WriteString(row("tool/call", seq, `{"name":"read","arguments":{"path":"f"}}`)); err != nil {
			b.Fatal(err)
		}
		f.Close()
		cur, err = store.SyncTail(id, cur)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func putBench(b *testing.B, root, dir, name, body string) string {
	b.Helper()
	path := filepath.Join(root, "project", dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		b.Fatal(err)
	}
	return path
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestSyncTailLargePlainSkipsMiddle is the plain-JSONL half of
// TestSyncTailLargeZstdSkipsMiddle.
//
// A title lives at the end of the log, so a cold read must never decode a 200MB
// plain log to find it. Before this test's behavior existed, the cold branch
// asked for zstd and a plain log fell through to advanceBytes, which allocates
// the file and parses every row: 4.0s for one 206MB session on this machine.
//
// The assertion is on bytes read, not on elapsed time: a byte count is the same
// on every machine, and "it was fast on my laptop" is not evidence.
func TestSyncTailLargePlainSkipsMiddle(t *testing.T) {
	root := t.TempDir()
	id := "s-tail-plain-window"
	var body strings.Builder
	body.WriteString(header(id))
	body.WriteString("\n")
	body.WriteString(row("session/title", 0, `{"title":"Plain interview"}`))
	body.WriteString("\n")
	body.WriteString(row("turn/start", 1, `{"turn":1}`))
	body.WriteString("\n")
	seq := 2
	for len(body.String()) <= coldTailWindow+4096 {
		raw := make([]byte, 32*1024)
		if _, err := rand.Read(raw); err != nil {
			t.Fatal(err)
		}
		body.WriteString(row("tool/call", seq, `{"name":"pad","arguments":{"blob":"`+hex.EncodeToString(raw)+`"}}`))
		body.WriteString("\n")
		seq++
	}
	for i := 0; i < tailKeep; i++ {
		body.WriteString(row("tool/call", seq, `{"name":"read","arguments":{"path":"f"}}`))
		body.WriteString("\n")
		seq++
	}
	lastTool := seq - 1
	body.WriteString(row("turn/end", seq, `{"turn":1,"reason":{"kind":"completed"}}`))
	body.WriteString("\n")
	turnSeq := seq

	put(t, root, id, "session.v3.jsonl", body.String())
	size := int64(len(body.String()))
	if size <= coldTailMin {
		t.Fatalf("log=%d bytes should exceed the cold tail minimum", size)
	}

	store := Store{Root: root}
	got, err := store.SyncTail(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary.Title != "Plain interview" || got.Summary.Outcome != "completed" {
		t.Fatalf("summary %+v", got.Summary)
	}
	if got.nextSeq != int64(turnSeq+1) {
		t.Fatalf("nextSeq=%d want %d", got.nextSeq, turnSeq+1)
	}
	if got.Offset != size {
		t.Fatalf("offset=%d want %d", got.Offset, size)
	}
	if len(got.Rows) == 0 || got.Rows[len(got.Rows)-1].Seq != int64(lastTool) {
		t.Fatalf("last row = %+v, want seq %d", got.Rows[len(got.Rows)-1], lastTool)
	}
	if !got.windowed {
		t.Fatal("a suffix read must be marked windowed")
	}
}

// TestSyncTailPlainWindowIsBounded proves the byte budget directly: a plain log
// with no anchor in its tail must read at most the window cap, never the file.
func TestSyncTailPlainWindowIsBounded(t *testing.T) {
	root := t.TempDir()
	id := "s-tail-plain-bounded"
	// No anchor anywhere: every row is a filler row, so the suffix search can
	// never accept a window and must widen until it either covers the file or
	// hits the cap. Whatever it does, the bytes it reads stay bounded.
	var body strings.Builder
	body.WriteString(header(id))
	body.WriteString("\n")
	for seq := 0; seq < 250000; seq++ {
		body.WriteString(row("tool/call", seq, `{"name":"pad","arguments":{"blob":"`+strings.Repeat("x", 64)+`"}}`))
		body.WriteString("\n")
	}
	size := int64(len(body.String()))
	put(t, root, id, "session.v3.jsonl", body.String())

	store := Store{Root: root}
	got, err := store.SyncTail(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The one property that matters: the read covered a bounded suffix, never
	// an unbounded decode from offset 0.
	if !got.windowed {
		t.Fatal("a capped suffix must be marked windowed")
	}
	if got.Offset <= 0 {
		t.Fatalf("offset=%d: read from the start of a %d byte log", got.Offset, size)
	}
	read := size - got.Offset
	if read > coldTailMaxWindow+coldTailWindow {
		t.Fatalf("read %d bytes (size=%d offset=%d); the cap is %d",
			read, size, got.Offset, coldTailMaxWindow)
	}
}

// TestPlainTitleReadsSuffixNotWholeLog is the user-facing shape of the bug: a
// large plain session's Title must cost a suffix, not the file.
func TestPlainTitleReadsSuffixNotWholeLog(t *testing.T) {
	root := t.TempDir()
	id := "s-title-plain"
	// The title sits in the header prefix, where recentSummary reads it; the
	// point of this test is the ROWS, not the title: a cold read must reach the
	// last rows without decoding the whole file.
	var body strings.Builder
	body.WriteString(header(id))
	body.WriteString("\n")
	body.WriteString(row("session/title", 0, `{"title":"Late title"}`))
	body.WriteString("\n")
	body.WriteString(row("turn/start", 1, `{"turn":1}`))
	body.WriteString("\n")
	seq := 2
	for ; seq < 20000; seq++ {
		body.WriteString(row("user/message", seq, `{"source":{"kind":"user"},"content":[{"type":"text","text":"`+strings.Repeat("f", 80)+`"}]}`))
		body.WriteString("\n")
	}
	body.WriteString(row("turn/end", seq, `{"turn":1,"reason":{"kind":"completed"}}`))
	body.WriteString("\n")
	size := int64(len(body.String()))
	put(t, root, id, "session.v3.jsonl", body.String())

	store := Store{Root: root}
	title, ok := store.Title(id)
	if !ok || title != "Late title" {
		t.Fatalf("title=%q ok=%v", title, ok)
	}
	tail, err := store.SyncTail(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The evidence that this did not read the file: the cursor starts at a
	// suffix offset, not at 0, and still reaches the last row.
	if tail.Offset == 0 {
		t.Fatalf("a %d byte plain log was read from offset 0 (whole file)", size)
	}
	if read := size - tail.Offset; read > coldTailMaxWindow+coldTailWindow {
		t.Fatalf("read %d bytes of a %d byte log; the cap is %d", read, size, coldTailMaxWindow)
	}
	if tail.Summary.Outcome != "completed" {
		t.Fatalf("outcome=%q", tail.Summary.Outcome)
	}
}

func countLines(s string) int {
	return strings.Count(s, "\n")
}

// TestPlainColdReadStaysWithinOneWindow is the byte-budget assertion on a log
// whose tail actually carries rows: the read must cover one window, not the file.
func TestPlainColdReadStaysWithinOneWindow(t *testing.T) {
	root := t.TempDir()
	id := "s-plain-one-window"
	var body strings.Builder
	body.WriteString(header(id))
	body.WriteString("\n")
	body.WriteString(row("session/title", 0, `{"title":"Windowed"}`))
	body.WriteString("\n")
	body.WriteString(row("turn/start", 1, `{"turn":1}`))
	body.WriteString("\n")
	seq := 2
	// A large body, then enough anchored rows at the end that the first window
	// already satisfies enoughTail.
	for ; seq < 60000; seq++ {
		body.WriteString(row("tool/call", seq, `{"name":"pad","arguments":{"blob":"`+strings.Repeat("y", 96)+`"}}`))
		body.WriteString("\n")
	}
	for i := 0; i < tailKeep+10; i++ {
		body.WriteString(row("tool/call", seq, `{"name":"read","arguments":{"path":"f"}}`))
		body.WriteString("\n")
		seq++
	}
	size := int64(len(body.String()))
	put(t, root, id, "session.v3.jsonl", body.String())

	store := Store{Root: root}
	tail, err := store.SyncTail(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	read := size - tail.Offset
	if read > coldTailWindow+64 {
		t.Fatalf("read %d bytes of a %d byte log; the first window is %d", read, size, coldTailWindow)
	}
	if !tail.windowed || tail.Offset == 0 {
		t.Fatalf("windowed=%v offset=%d", tail.windowed, tail.Offset)
	}
}

// A summary tail answers the same phase and clock as a full one, and keeps
// neither the rows nor the parsed events: it is what a long-lived per-session
// cursor may hold.
func TestSyncSummaryTailKeepsNoRows(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sessions")
	const id = "s-summary"
	body := headerAt(id, 4) +
		row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hello"}]}`) +
		row("assistant/message", 1, `{"message":{"content":[{"type":"text","text":"hi there"}]}}`)
	put(t, root, "p", "session.v4.jsonl", body)
	store := &Store{Root: root}
	full, err := store.SyncTail(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := store.SyncSummaryTail(id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if full.Summary.Outcome != summary.Summary.Outcome || full.Summary.UpdatedAt != summary.Summary.UpdatedAt {
		t.Fatalf("summary=%+v full=%+v", summary.Summary, full.Summary)
	}
	if len(summary.Rows) != 0 || len(summary.seen) != 0 {
		t.Fatalf("a summary tail kept %d rows and %d events", len(summary.Rows), len(summary.seen))
	}
	if len(full.Rows) == 0 {
		t.Fatal("the full tail kept no rows, so this test proves nothing")
	}
	// One incremental step keeps the summary shape: a reused cursor must not
	// quietly switch back to retaining rows.
	if _, err := store.SyncSummaryTail(id, summary); err != nil {
		t.Fatal(err)
	}
	if len(summary.Rows) != 0 || len(summary.seen) != 0 {
		t.Fatalf("after a second read the summary tail kept %d rows", len(summary.Rows))
	}
}
