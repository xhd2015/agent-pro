package sessions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// A transcript row has to stay small: it rides every poll, and a 200 KB bash
// output would ride it too. So the row carries only what a line can say -- how
// the call ended, how long it took, which file it named -- and the text itself is
// read when a reader asks for it. This file is that read.
const (
	// ToolPartDefaultCap is what a transcript card asks for: enough to draw the
	// first lines, and the counts that say how much is missing.
	ToolPartDefaultCap = 1 << 10
	// ToolPartMaxCap is the most one read may return, so "open the full output"
	// cannot pull a 300 MB dump into a browser tab.
	ToolPartMaxCap = 2 << 20
	// toolPartScanWindow is how far back the first step reads, and it doubles per
	// step up to the max. A call and its result sit in the same step, so the
	// narrow first window answers the common case -- a row the pane just drew --
	// without decoding a whole megabyte of history.
	toolPartScanWindow    = int64(256 << 10)
	toolPartScanMaxWindow = int64(2 << 20)
	// toolPartScanLimit and toolPartScanBytes bound the search: past them the
	// answer is "it is further back than this read goes", not a hang. Sixteen
	// megabytes is hundreds of transcript pages; a call older than that is not one
	// a reader fell onto by scrolling this pane.
	toolPartScanLimit = int64(40)
	toolPartScanBytes = int64(16 << 20)
)

// ErrToolCallNotFound answers a seq that is not a tool call in this session, or
// is older than the search window. The difference matters to the caller: one is
// a bad request, the other a limit, and both are 404 with a reason.
var ErrToolCallNotFound = errors.New("tool call not found")

// ErrToolCallTooOld answers a call further back than one read scans. It is the
// same 404 as a wrong seq, but a different sentence: the reader can act on "this
// is old" (load earlier pages) and cannot act on "no such call".
var ErrToolCallTooOld = errors.New("tool call is further back than one read scans")

// ToolPartText is one half of a call's detail, measured before it was capped.
type ToolPartText struct {
	Text  string `json:"text"`
	Bytes int64  `json:"bytes"`
	Lines int    `json:"lines"`
	// Truncated means Text is the head of a longer value; Bytes and Lines still
	// describe the whole one.
	Truncated bool `json:"truncated"`
}

// ToolPart is one tool call read in full: what it was given, what it answered,
// and the two times that bound it.
type ToolPart struct {
	CallID    string       `json:"callId,omitempty"`
	Tool      string       `json:"tool,omitempty"`
	State     string       `json:"state"`
	StartedAt int64        `json:"startedAt,omitempty"`
	SettledAt int64        `json:"settledAt,omitempty"`
	Args      ToolPartText `json:"args"`
	Result    ToolPartText `json:"result"`
	Image     *ToolImage   `json:"image,omitempty"`
}

// ToolPart reads one call and its result by the call row's seq.
//
// It walks back from the end of the log a frame-aligned window at a time, because
// the row a reader asks about is almost always in the tail the pane just drew;
// only a reader who scrolled far back pays for more. The pair is complete because
// the result is written after the call and before the step's end, so a window
// that holds the call holds its answer.
func (s *Store) ToolPart(id string, seq int64, limit int64) (ToolPart, error) {
	// A log's first event is seq 0, so zero is a real address; only a negative
	// one is not. The HTTP layer is what rejects a missing parameter.
	if seq < 0 {
		return ToolPart{}, ErrToolCallNotFound
	}
	if limit <= 0 {
		limit = ToolPartDefaultCap
	}
	if limit > ToolPartMaxCap {
		limit = ToolPartMaxCap
	}
	a, err := s.lookupArtifact(id)
	if err != nil {
		return ToolPart{}, err
	}
	info, err := os.Lstat(a.path)
	if err != nil {
		return ToolPart{}, err
	}
	size := info.Size()
	if size <= 0 {
		return ToolPart{}, ErrToolCallNotFound
	}
	call, window, windowEvents, ok, err := findToolCall(a, size, seq)
	if err != nil {
		return ToolPart{}, err
	}
	if !ok {
		return ToolPart{}, ErrToolCallNotFound
	}
	result, answered, err := findToolResult(a, size, window, windowEvents, call)
	if err != nil {
		return ToolPart{}, err
	}
	part := ToolPart{
		CallID:    eventCallID(call),
		Tool:      toolName(call),
		StartedAt: call.Time,
		State:     "running",
		Args:      capToolText(toolArgumentsJSON(call), limit),
	}
	if answered {
		part.SettledAt = result.Time
		_, isError, content := toolResultEnvelope(result)
		part.State = "ok"
		if isError {
			part.State = "error"
		}
		part.Result = capToolText(toolResultPlainText(content), limit)
		part.Image = toolResultImage(content)
	}
	return part, nil
}

// findToolCall walks backwards until the window whose seq range holds this call,
// and returns that window (its start and its decoded events) so the result can be
// found without decoding the same bytes twice.
//
// The walk starts at the end of the log because the row a reader opens is almost
// always in the tail the pane just drew. A seq the walk never reaches is answered
// as too old rather than as absent: the call may well be there, it is just
// further back than this read goes.
func findToolCall(a artifact, size, seq int64) (Event, int64, []Event, bool, error) {
	end := size
	covered := false
	window := toolPartScanWindow
	scanned := int64(0)
	for step := int64(0); step < toolPartScanLimit && end > 0 && scanned < toolPartScanBytes; step++ {
		start := end - window
		if start < 0 {
			start = 0
		}
		// Anchor on a frame boundary: a zstd window cut mid-frame decodes nothing.
		if a.encoding == "zstd" && start > 0 {
			if aligned, ok, err := frameStartBefore(a.path, start, window); err != nil {
				return Event{}, 0, nil, false, err
			} else if ok && aligned < start {
				start = aligned
			}
		}
		events, err := readEventRange(a, start, end)
		if err != nil {
			return Event{}, 0, nil, false, err
		}
		scanned += end - start
		for _, event := range events {
			if event.Type == "tool/call" && event.Seq == seq {
				return event, start, events, true, nil
			}
		}
		if len(events) > 0 {
			newest := events[len(events)-1].Seq
			// The log ends before this seq: it was never written, so walking
			// further back cannot find it and saying "too old" would be wrong.
			if step == 0 && newest < seq {
				return Event{}, 0, nil, false, ErrToolCallNotFound
			}
			// This window answers whether seq lives here: it spans the seq when
			// it starts at or before it and does not end before it.
			if events[0].Seq <= seq && newest >= seq {
				covered = true
			}
		}
		if start == 0 {
			break
		}
		end = start
		if window < toolPartScanMaxWindow {
			window *= 2
		}
	}
	if covered {
		return Event{}, 0, nil, false, ErrToolCallNotFound
	}
	return Event{}, 0, nil, false, ErrToolCallTooOld
}

// findToolResult looks for the answer in the window the call came from, and reads
// forward only when that window does not reach it. The pair is written in one
// step, so the second read is the exception, not the path.
func findToolResult(a artifact, size, window int64, windowEvents []Event, call Event) (Event, bool, error) {
	callID := eventCallID(call)
	if callID == "" {
		return Event{}, false, nil
	}
	if event, ok := toolResultIn(windowEvents, call.Seq, callID); ok {
		return event, true, nil
	}
	if window+toolPartScanWindow >= size {
		return Event{}, false, nil
	}
	events, err := readEventRange(a, window, size)
	if err != nil {
		return Event{}, false, err
	}
	if event, ok := toolResultIn(events, call.Seq, callID); ok {
		return event, true, nil
	}
	return Event{}, false, nil
}

func toolResultIn(events []Event, callSeq int64, callID string) (Event, bool) {
	for _, event := range events {
		if event.Type != "tool/result" || event.Seq <= callSeq {
			continue
		}
		if toolResultCallID(event) == callID {
			return event, true
		}
	}
	return Event{}, false
}

// readEventRange decodes the events in [from, to). A range that starts mid-frame
// yields nothing until the next frame boundary, which is why callers align.
func readEventRange(a artifact, from, to int64) ([]Event, error) {
	if to <= from {
		return nil, nil
	}
	f, err := openArtifact(a.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, to-from)
	n, err := f.ReadAt(buf, from)
	if err != nil && err != io.EOF {
		return nil, err
	}
	buf = buf[:n]
	if a.encoding != "zstd" {
		return decodeToolEvents(buf, false)
	}
	frames, _, _, err := scanZstdFrames(buf)
	if err != nil {
		return nil, err
	}
	out := make([]Event, 0, 32)
	for _, frame := range frames {
		plain, err := decodeZstdFrame(buf[frame.start:frame.end])
		if err != nil {
			return nil, fmt.Errorf("decode frame at byte %d: %w", from+int64(frame.start), err)
		}
		events, err := decodeToolEvents(plain, true)
		if err != nil {
			return nil, err
		}
		out = append(out, events...)
	}
	return out, nil
}

// decodeToolEvents keeps only the two event types this read follows, and it
// finds them by scanning the line before parsing it.
//
// That pre-filter is not a micro-optimisation: a session row can carry a 300 KB
// assistant message, and one read of a 1 MiB window holds thousands of them. A
// byte search for `"type":"tool/` costs a few microseconds per line; parsing
// every envelope costs seconds, which is the difference between a tab that opens
// and one that hangs.
func decodeToolEvents(data []byte, complete bool) ([]Event, error) {
	if !complete {
		if idx := bytes.LastIndexByte(data, '\n'); idx >= 0 {
			data = data[:idx+1]
		} else {
			return nil, nil
		}
	}
	rows, err := decodeEventLines(onlyToolLines(data), toolEventInterest)
	if err != nil {
		return nil, err
	}
	out := make([]Event, 0, len(rows))
	for _, row := range rows {
		out = append(out, Event{Type: row.Type, Seq: row.Seq, Time: row.Time, Data: row.Data})
	}
	return out, nil
}

// toolEventInterest is what the batch decoder is allowed to keep: the envelope
// of everything else is parsed but its payload is dropped.
func toolEventInterest(typ string) bool {
	return typ == "tool/call" || typ == "tool/result"
}

// onlyToolLines drops every line whose type is not a tool event, before any JSON
// parsing happens.
func onlyToolLines(data []byte) []byte {
	const marker = `"type":"tool/`
	out := make([]byte, 0, len(data)/16)
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			break
		}
		line := data[:idx]
		data = data[idx+1:]
		if !bytes.Contains(line, []byte(marker)) {
			continue
		}
		out = append(out, line...)
		out = append(out, '\n')
	}
	return out
}

// toolArgumentsJSON is a call's arguments as a reader wants to see them: the
// object indented, or the raw text when the producer wrote something that is not
// an object. A producer double-encodes them as a string, which is unwrapped.
func toolArgumentsJSON(call Event) string {
	var data struct {
		Arguments json.RawMessage `json:"arguments"`
	}
	if json.Unmarshal(call.Data, &data) != nil {
		return ""
	}
	raw := bytes.TrimSpace(data.Arguments)
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var encoded string
		if json.Unmarshal(raw, &encoded) != nil {
			return ""
		}
		raw = []byte(encoded)
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, raw, "", "  ") == nil {
		return pretty.String()
	}
	return string(raw)
}

// capToolText measures a value in full and returns its head.
func capToolText(text string, limit int64) ToolPartText {
	bytesTotal := int64(len(text))
	part := ToolPartText{Bytes: bytesTotal, Text: text}
	// A trailing newline ends the last line, it does not start an empty one: a
	// reader counting 3,128 lines must not be told 3,129.
	if bytesTotal > 0 {
		part.Lines = strings.Count(text, "\n")
		if !strings.HasSuffix(text, "\n") {
			part.Lines++
		}
	}
	if bytesTotal <= limit {
		return part
	}
	// Cut on a rune boundary so a multi-byte character is never torn in half.
	cut := int(limit)
	for cut > 0 && cut < len(text) && !utf8Start(text[cut]) {
		cut--
	}
	part.Text = text[:cut]
	part.Truncated = true
	return part
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
