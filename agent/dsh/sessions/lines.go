package sessions

// Reading a session artifact means producing complete lines from a byte range.
// The encoding changes only two things about that: where a cursor may legally
// start, and how bytes become lines. Everything else -- growing the window until
// a whole line fits, the event budget, the Next/Done/More bookkeeping -- is the
// same work.
//
// This file is the one place that difference lives. Before it, three readers
// (batch, whole-range, streaming) each branched on the encoding, and the window
// growth existed four times; the plain copy in the batch reader had lost it, so a
// single 1.24MB event froze that session's consumer fold forever. A shared loop
// cannot lose a step that only exists once.

import (
	"bytes"
	"fmt"
	"io"
)

// lineDecoder turns the bytes of one read window into complete lines.
//
// The window is read by the caller, so both encodings share one file handle and
// one read. Decode reports needMore when the buffer ended inside a unit the
// encoding cannot cut (a JSONL line, a zstd frame): the caller then widens the
// window instead of returning an empty batch, which is what used to look like
// "nothing to do" and stopped the cursor for good.
type lineDecoder interface {
	Decode(batch *LogBatch, ref LogRef, buf []byte, from int64, atEnd bool, opts ReadLogOptions, maxEvents int) (needMore bool, err error)
	// StartAtOrBefore returns a cursor start at or before end-window, and whether
	// one exists. A JSONL cursor starts after a newline; a zstd cursor on a frame
	// boundary.
	StartAtOrBefore(end, window int64) (int64, bool, error)
}

// lineDecoderFor returns the decoder for one artifact's encoding.
func lineDecoderFor(a artifact) lineDecoder {
	if a.encoding == "zstd" {
		return zstdLineDecoder{path: a.path}
	}
	return plainLineDecoder{path: a.path}
}

// plainLineDecoder reads JSONL directly: the bytes already are lines.
type plainLineDecoder struct{ path string }

func (plainLineDecoder) Decode(batch *LogBatch, ref LogRef, buf []byte, from int64, atEnd bool, opts ReadLogOptions, maxEvents int) (bool, error) {
	// A window that holds no newline holds no complete line: the event is longer
	// than the window. decodeJSONLWindow would answer "no events, no progress" for
	// that, which is indistinguishable from an idle log, so ask for a wider window
	// instead. This is the case that froze the fold.
	if !atEnd && bytes.IndexByte(buf, '\n') < 0 {
		return true, nil
	}
	decoded, err := decodeJSONLWindow(*batch, ref, buf, from, atEnd, opts, maxEvents)
	if err != nil {
		return false, err
	}
	*batch = decoded
	return false, nil
}

func (d plainLineDecoder) StartAtOrBefore(end, window int64) (int64, bool, error) {
	return suffixLineStart(d.path, end, window)
}

// zstdLineDecoder decodes frames first: concatenated zstd frames, each holding
// whole lines.
type zstdLineDecoder struct{ path string }

func (d zstdLineDecoder) Decode(batch *LogBatch, ref LogRef, buf []byte, from int64, atEnd bool, opts ReadLogOptions, maxEvents int) (bool, error) {
	frames, _, torn, err := scanZstdFrames(buf)
	if err != nil {
		return false, err
	}
	if len(frames) == 0 && torn && !atEnd {
		// The window ended inside a frame the file already holds: widen rather
		// than report a torn artifact that is not torn.
		return true, nil
	}
	next, more, err := decodeZstdFrames(batch, ref, buf, frames, from, opts, maxEvents, from == 0)
	if err != nil {
		return false, err
	}
	batch.Next = next
	batch.More = more || (from+int64(len(buf)) < ref.Size)
	batch.Torn = torn && atEnd
	batch.Done = batch.Next == ref.Size && !batch.Torn
	if batch.Torn {
		batch.More = false
	}
	return false, nil
}

func (d zstdLineDecoder) StartAtOrBefore(end, window int64) (int64, bool, error) {
	return frameStartBefore(d.path, end, window)
}

// readLogWindow reads one artifact from from, widening the window until it holds
// a complete unit or reaches maxWindow.
//
// The final read is bounded on purpose: an event larger than maxWindow is a
// failure worth naming, not a reason to load an arbitrarily large file into
// memory. Reporting it as an error is also what keeps a caller from retrying the
// same dead offset forever.
func readLogWindow(f io.ReaderAt, a artifact, ref LogRef, opts ReadLogOptions, window, maxWindow int64, maxEvents int) (LogBatch, error) {
	batch := LogBatch{Ref: ref}
	from := opts.From
	if from < 0 {
		from = 0
	}
	if from > ref.Size {
		batch.Rewound = true
		batch.More = true
		return batch, nil
	}
	if from == ref.Size {
		batch.Next = from
		batch.Done = true
		return batch, nil
	}
	decoder := lineDecoderFor(a)
	remaining := ref.Size - from
	if window > remaining {
		window = remaining
	}
	for {
		if window > remaining {
			window = remaining
		}
		buf := make([]byte, window)
		n, err := f.ReadAt(buf, from)
		if err != nil && err != io.EOF {
			return batch, err
		}
		buf = buf[:n]
		atEnd := from+int64(n) >= ref.Size
		needMore, err := decoder.Decode(&batch, ref, buf, from, atEnd, opts, maxEvents)
		if err != nil {
			return batch, err
		}
		if !needMore {
			return batch, nil
		}
		if window >= maxWindow || window >= remaining {
			return batch, fmt.Errorf("session %s: event at byte %d exceeds the %d-byte read window",
				a.path, from, maxWindow)
		}
		next, ok := widenWindow(window, maxWindow, remaining)
		if !ok {
			return batch, fmt.Errorf("session %s: event at byte %d exceeds the %d-byte read window",
				a.path, from, maxWindow)
		}
		if next > maxWindow {
			next = maxWindow
		}
		window = next
	}
}

// widenWindow returns the next window in a doubling suffix search, and whether one
// is available.
//
// This predicate was copied into every cold read (a tail, a view cursor, a batch)
// and is the piece that drifts: one copy of it asked for the compressed encoding
// by name and the plain path lost the step entirely. One home, one rule: keep
// doubling while the file is still larger than the next window, and stop once the
// next window would pass the cap and the file would not fit anyway.
func widenWindow(window, maxWindow, size int64) (int64, bool) {
	if window >= size {
		return 0, false
	}
	next := window * 2
	if next > maxWindow && size > next {
		return 0, false
	}
	return next, true
}

// lineStream opens one artifact as a stream of plain bytes: the file itself for
// JSONL, a zstd decoder over the file for a compressed log. The caller reads lines
// from the result and must call release when done.
//
// This is the third shape a reader needs (after "one window" and "one range"), and
// it used to be hand-rolled at each call site with its own pool handling. Keeping
// it here means a decorated reader -- a limit, a buffer -- wraps one thing, not one
// per encoding.
func lineStream(a artifact) (io.Reader, func(), error) {
	f, err := openArtifact(a.path)
	if err != nil {
		return nil, nil, err
	}
	reader, releaseDecoder, err := streamReader(a, f)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return reader, func() {
		releaseDecoder()
		f.Close()
	}, nil
}

// streamReader decodes r according to the artifact's encoding, for a caller that
// supplies its own reader -- a limited prefix, a buffered section -- instead of the
// whole file. release returns the decoder to the pool and does not close r.
func streamReader(a artifact, r io.Reader) (io.Reader, func(), error) {
	if a.encoding != "zstd" {
		return r, func() {}, nil
	}
	dec, err := zstdStream(r)
	if err != nil {
		return nil, nil, err
	}
	return dec, func() { releaseZstdStream(dec) }, nil
}
