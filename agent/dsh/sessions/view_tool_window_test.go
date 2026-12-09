package sessions

import (
	"fmt"
	"math/rand"
	"testing"
)

// bigFrameText is incompressible enough that a frame built from it exceeds the
// cold tail window on its own, which is what lets a fixture put a frame
// boundary between two events on purpose.
func bigFrameText(seed int64, size int) string {
	rng := rand.New(rand.NewSource(seed))
	const hex = "0123456789abcdef"
	out := make([]byte, size)
	for i := range out {
		out[i] = hex[rng.Intn(len(hex))]
	}
	return string(out)
}

// A call and its answer can land on opposite sides of a window boundary: the tail
// fold sees the answer with no call to put it on, and paging back prepends the
// call. The call must pick its answer up then.
//
// Without that join the row kept saying "running" for a finished call -- a reader
// scrolling back saw a `bash` that had completed as still executing, while the
// detail read (which reads the pair by seq) said ok.
func TestPrependedCallKeepsItsAnswer(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	id := "s-prepend-answer"
	blob := zstdFrameTB(t, header(id))
	blob = append(blob, zstdFrameTB(t, row("user/message", 0,
		`{"source":{"kind":"user"},"content":[{"type":"text","text":"go"}]}`))...)
	// The call's own frame is larger than the cold tail window, so the window
	// starts at the next frame: the answer arrives before its call.
	blob = append(blob, zstdFrameTB(t, row("tool/call", 1, fmt.Sprintf(
		`{"callId":"c1","name":"bash","arguments":{"command":"%s"}}`, bigFrameText(7, 3<<20))))...)
	blob = append(blob, zstdFrameTB(t, row("tool/result", 2,
		`{"message":{"toolCallId":"c1","content":[{"type":"text","text":"ok"}]}}`))...)
	blob = append(blob, zstdFrameTB(t, row("assistant/message", 3,
		`{"message":{"content":[{"type":"text","text":"done"}]}}`))...)
	put(t, root, id, "session.v3.jsonl.zstd", string(blob))
	store := Store{Root: root}
	// The pane opens on the tail first, which is what caches the cursor.
	if _, err := store.ViewTail(id, 1); err != nil {
		t.Fatal(err)
	}
	view, err := store.ViewTailBefore(id, 4, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range view.Rows {
		if row.Seq != 1 || row.Kind != "tool" {
			continue
		}
		if row.Pending || row.Error || row.Interrupted {
			t.Fatalf("the answer is in the log; the row must say so: %+v", row)
		}
		if row.DurationMs <= 0 {
			t.Fatalf("duration missing: %+v", row)
		}
		return
	}
	t.Fatalf("call row missing (rows=%d)", len(view.Rows))
}

// The other half of the same split: the call is older than the window and the
// turn that owned it has ended, with no answer anywhere. That is interrupted, not
// running -- and not a failure nobody reported.
func TestPrependedCallWithoutAnswerIsInterrupted(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	id := "s-prepend-cut"
	blob := zstdFrameTB(t, header(id))
	blob = append(blob, zstdFrameTB(t, row("user/message", 0,
		`{"source":{"kind":"user"},"content":[{"type":"text","text":"go"}]}`))...)
	blob = append(blob, zstdFrameTB(t, row("turn/start", 1, `{"turn":1}`))...)
	blob = append(blob, zstdFrameTB(t, row("tool/call", 2, fmt.Sprintf(
		`{"callId":"c1","name":"bash","arguments":{"command":"%s"}}`, bigFrameText(9, 3<<20))))...)
	blob = append(blob, zstdFrameTB(t, row("turn/end", 3, `{"turn":1,"reason":{"kind":"completed"}}`))...)
	blob = append(blob, zstdFrameTB(t, row("assistant/message", 4,
		`{"message":{"content":[{"type":"text","text":"done"}]}}`))...)
	put(t, root, id, "session.v3.jsonl.zstd", string(blob))
	store := Store{Root: root}
	if _, err := store.ViewTail(id, 1); err != nil {
		t.Fatal(err)
	}
	view, err := store.ViewTailBefore(id, 5, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range view.Rows {
		if row.Seq != 2 || row.Kind != "tool" {
			continue
		}
		if row.Pending {
			t.Fatalf("its turn ended: the row must not still be running: %+v", row)
		}
		if !row.Interrupted || row.Error {
			t.Fatalf("no answer and no error: interrupted: %+v", row)
		}
		return
	}
	t.Fatalf("call row missing (rows=%d)", len(view.Rows))
}
