package sessions

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeBothEncodings stores the same event stream twice, once as JSONL and once as
// concatenated zstd frames, and returns both roots. Every parity test drives one
// stream through both readers, so a difference can only come from the reader.
func writeBothEncodings(t *testing.T, id string, rows []string) (plainRoot, zstdRoot string) {
	t.Helper()
	plain := strings.Join(rows, "\n") + "\n"
	if !strings.HasSuffix(plain, "\n") {
		plain += "\n"
	}
	plainRoot = t.TempDir()
	put(t, plainRoot, id, "session.v4.jsonl", plain)

	zstdRoot = t.TempDir()
	put(t, zstdRoot, id, "session.v4.jsonl.zstd", framesOfRows(t, rows))
	return plainRoot, zstdRoot
}

// framesOfRows encodes each row in its own frame. A real writer cuts frames at
// event boundaries, never inside a row, so a fixture that sliced raw bytes would
// test a log the store cannot produce.
func framesOfRows(t *testing.T, rows []string) string {
	t.Helper()
	var out strings.Builder
	for _, r := range rows {
		out.Write(encodeFrame(t, r+"\n"))
	}
	return out.String()
}

// incompressible returns hex of n random bytes: twice as many characters as
// entropy, so a zstd frame of it stays large. A repeated character would compress
// hundreds-to-one and the frame would never need a wider window, which would make
// the oversized-event tests pass without testing anything.
func incompressible(t *testing.T, n int) string {
	t.Helper()
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)
}

// TestEncodingParityReadsTheSameStream is the equivalence proof: the same bytes,
// stored both ways, must answer the same events, the same Next, and the same
// Done/More. "It can be read" is not the property the two paths have to hold; they
// have to agree.
func TestEncodingParityReadsTheSameStream(t *testing.T) {
	id := "s-parity"
	rows := []string{
		header(id),
		row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"one"}]}`),
		row("assistant/message", 1, `{"message":{"content":[{"type":"text","text":"two"}]}}`),
		row("turn/end", 2, `{"turn":1,"reason":{"kind":"completed"}}`),
	}
	plainRoot, zstdRoot := writeBothEncodings(t, id, rows)

	type outcome struct {
		Seqs  []int64
		Next  int64
		Done  bool
		More  bool
		Torn  bool
		Types []string
	}
	read := func(root string) outcome {
		store := Store{Root: root}
		batch, err := store.ReadLog(id, ReadLogOptions{})
		if err != nil {
			t.Fatalf("read %s: %v", filepath.Base(root), err)
		}
		var got outcome
		for _, event := range batch.Events {
			got.Seqs = append(got.Seqs, event.Seq)
			got.Types = append(got.Types, event.Type)
		}
		got.Next, got.Done, got.More, got.Torn = batch.Next, batch.Done, batch.More, batch.Torn
		return got
	}

	plain, compressed := read(plainRoot), read(zstdRoot)
	if len(plain.Seqs) != len(compressed.Seqs) {
		t.Fatalf("event count differs: plain=%v zstd=%v", plain.Seqs, compressed.Seqs)
	}
	for i := range plain.Seqs {
		if plain.Seqs[i] != compressed.Seqs[i] || plain.Types[i] != compressed.Types[i] {
			t.Fatalf("event %d differs: plain=(%d,%s) zstd=(%d,%s)",
				i, plain.Seqs[i], plain.Types[i], compressed.Seqs[i], compressed.Types[i])
		}
	}
	// The file sizes differ by the compression, so Next cannot be compared
	// directly; what must match is the state the cursor reports.
	if plain.Done != compressed.Done || plain.More != compressed.More || plain.Torn != compressed.Torn {
		t.Fatalf("cursor state differs: plain done=%v more=%v torn=%v, zstd done=%v more=%v torn=%v",
			plain.Done, plain.More, plain.Torn, compressed.Done, compressed.More, compressed.Torn)
	}
	if !plain.Done || !compressed.Done {
		t.Fatalf("a complete read must be Done: plain=%v zstd=%v", plain.Done, compressed.Done)
	}
	// Next lands at the end of each artifact's own bytes.
	for _, root := range []string{plainRoot, zstdRoot} {
		store := Store{Root: root}
		batch, err := store.ReadLog(id, ReadLogOptions{})
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(batch.Ref.Path)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Next != info.Size() {
			t.Fatalf("%s: Next=%d size=%d", filepath.Base(root), batch.Next, info.Size())
		}
	}
}

// TestOversizedEventAdvancesBothEncodings is the incident that froze a session's
// consumer fold: a 1 MiB window meeting a 1.24 MB line. The plain path used to
// report "no events, no progress", which the caller could not distinguish from an
// idle log.
func TestOversizedEventAdvancesBothEncodings(t *testing.T) {
	id := "s-oversized"
	// One event far larger than the 1 MiB default window, in the shape that
	// produced it in the field: an assistant message whose recorded stream dwarfs
	// the message.
	// Hex of random text still compresses to about 57%, so this is sized to leave a
	// zstd frame clearly above the 1 MiB window: the growth path must be taken in
	// both encodings.
	blob := incompressible(t, 1200*1024)
	rows := []string{
		header(id),
		row("assistant/message", 1, `{"message":{"content":[{"type":"text","text":"big"}]},"stream":"`+blob+`"}`),
	}
	plainRoot := t.TempDir()
	put(t, plainRoot, id, "session.v4.jsonl", strings.Join(rows, "\n")+"\n")
	zstdRoot := t.TempDir()
	put(t, zstdRoot, id, "session.v4.jsonl.zstd", framesOfRows(t, rows))

	for _, root := range []string{plainRoot, zstdRoot} {
		store := Store{Root: root}
		// The fixture must actually exceed the window in BOTH encodings, or the
		// growth path is never taken and this test proves nothing.
		batch, err := store.ReadLog(id, ReadLogOptions{Window: 1 << 20})
		if err != nil {
			t.Fatalf("%s: %v", filepath.Base(root), err)
		}
		if info, statErr := os.Stat(batch.Ref.Path); statErr == nil && info.Size() <= 1<<20 {
			t.Fatalf("%s: fixture is %d bytes, not larger than the 1 MiB window", filepath.Base(root), info.Size())
		}
		// A 1 MiB window: the first read consumes the header, the second must grow
		// to hold the oversized row. Both encodings end in the same place.
		opts := ReadLogOptions{Window: 1 << 20}
		sawBig := false
		for attempt := 0; ; attempt++ {
			batch, err := store.ReadLog(id, opts)
			if err != nil {
				t.Fatalf("%s: read %d: %v", filepath.Base(root), attempt, err)
			}
			for _, event := range batch.Events {
				if event.Seq == 1 {
					sawBig = true
				}
			}
			if batch.Done {
				if !sawBig {
					t.Fatalf("%s: the oversized event was never returned", filepath.Base(root))
				}
				break
			}
			if !batch.More {
				t.Fatalf("%s: a non-final read must report More", filepath.Base(root))
			}
			if batch.Next <= opts.From && len(batch.Events) == 0 {
				t.Fatalf("%s: no progress at byte %d -- the freeze", filepath.Base(root), opts.From)
			}
			opts.From = batch.Next
			if attempt > 8 {
				t.Fatalf("%s: never reached the end", filepath.Base(root))
			}
		}
	}
}

// TestOversizedEventBeyondMaxWindowIsLoud: past the cap both encodings must say
// so, with the same failure, instead of returning a silent empty batch that a
// caller would retry forever.
func TestOversizedEventBeyondMaxWindowIsLoud(t *testing.T) {
	id := "s-too-big"
	blob := incompressible(t, 160*1024) // ~320 KB, over the 128 KB cap below
	rows := []string{
		header(id),
		row("user/message", 1, `{"source":{"kind":"user"},"content":[{"type":"text","text":"`+blob+`"}]}`),
	}
	plainRoot := t.TempDir()
	put(t, plainRoot, id, "session.v4.jsonl", strings.Join(rows, "\n")+"\n")
	zstdRoot := t.TempDir()
	put(t, zstdRoot, id, "session.v4.jsonl.zstd", framesOfRows(t, rows))

	for _, root := range []string{plainRoot, zstdRoot} {
		store := Store{Root: root}
		// A window below the row size, and a cap that still cannot hold it.
		opts := ReadLogOptions{Window: 64 << 10, MaxWindow: 128 << 10}
		var failure error
		for attempt := 0; attempt < 8; attempt++ {
			batch, err := store.ReadLog(id, opts)
			if err != nil {
				failure = err
				break
			}
			if batch.Done {
				break
			}
			opts.From = batch.Next
		}
		if failure == nil {
			t.Fatalf("%s: an event beyond the window cap was read silently", filepath.Base(root))
		}
		if !strings.Contains(failure.Error(), "exceeds the") {
			t.Fatalf("%s: unexpected failure: %v", filepath.Base(root), failure)
		}
	}
}

// TestWindowedReadReportsMoreUntilTheEnd pins the More/atEnd bookkeeping the two
// branches used to compute differently. A window that stops short of the end must
// say More; the read that reaches it must say Done and not More.
func TestWindowedReadReportsMoreUntilTheEnd(t *testing.T) {
	id := "s-window-state"
	var rows []string
	rows = append(rows, header(id))
	for seq := 0; seq < 40; seq++ {
		rows = append(rows, row("user/message", seq, `{"source":{"kind":"user"},"content":[{"type":"text","text":"`+strings.Repeat("z", 4000)+`"}]}`))
	}
	plain := strings.Join(rows, "\n") + "\n"
	plainRoot := t.TempDir()
	put(t, plainRoot, id, "session.v4.jsonl", plain)
	zstdRoot := t.TempDir()
	put(t, zstdRoot, id, "session.v4.jsonl.zstd", framesOfRows(t, rows))

	for _, root := range []string{plainRoot, zstdRoot} {
		store := Store{Root: root}
		// A small event budget forces several reads over a complete file.
		opts := ReadLogOptions{Window: 32 << 10, MaxEvents: 5}
		reads := 0
		for {
			batch, err := store.ReadLog(id, opts)
			if err != nil {
				t.Fatalf("%s: %v", filepath.Base(root), err)
			}
			reads++
			if batch.Done {
				if batch.More {
					t.Fatalf("%s: Done and More are both set on the final read", filepath.Base(root))
				}
				break
			}
			if !batch.More {
				t.Fatalf("%s: a partial read must report More", filepath.Base(root))
			}
			if batch.Next <= opts.From {
				t.Fatalf("%s: a partial read made no progress (Next=%d From=%d)", filepath.Base(root), batch.Next, opts.From)
			}
			opts.From = batch.Next
			if reads > 100 {
				t.Fatalf("%s: the read never reached the end", filepath.Base(root))
			}
		}
		if reads < 2 {
			t.Fatalf("%s: a %d-byte log read in %d window(s) -- the event budget was not applied", filepath.Base(root), len(plain), reads)
		}
	}
}
