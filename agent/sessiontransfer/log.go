package sessiontransfer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
)

// Event types the transfer core interprets while inspecting or rewriting a DSH
// log. Everything else is copied byte for byte.
const (
	eventWorkingDirectoryChange = "working-directory/change"
	eventTurnStart              = "turn/start"
	eventSystemMessage          = "system/message"
)

// validateEncoding reports whether encoding names a DSH session log encoding.
func validateEncoding(encoding string) error {
	switch encoding {
	case "zstd", "none":
		return nil
	}
	return fmt.Errorf("session: unsupported encoding %q", encoding)
}

// inspectResult is what the export side needs to know about a source log.
type inspectResult struct {
	header        Header
	id            string
	cwd           string
	lastSeq       int64
	attachmentIDs []string
}

// inspectLog decodes and validates one session log: the header, every event
// envelope (contiguous seq), the current working directory (newest
// working-directory/change, else the header cwd), the last seq and the
// attachment ids its events reference.
func inspectLog(logBytes []byte, encoding string) (inspectResult, error) {
	if err := validateEncoding(encoding); err != nil {
		return inspectResult{}, err
	}
	plain, err := DecodeLog(logBytes, encoding)
	if err != nil {
		return inspectResult{}, err
	}
	lines := splitLogLines(plain)
	if len(lines) == 0 {
		return inspectResult{}, errors.New("session: empty session log")
	}
	header, err := DecodeHeader(lines[0])
	if err != nil {
		return inspectResult{}, err
	}
	result := inspectResult{
		header:  header,
		id:      NormalizeSessionID(header.ID),
		cwd:     header.Cwd,
		lastSeq: -1,
	}
	eventData := make([][]byte, 0, len(lines)-1)
	next := int64(0)
	for index := 1; index < len(lines); index++ {
		event, err := DecodeEvent(lines[index], next)
		if err != nil {
			return inspectResult{}, err
		}
		next++
		result.lastSeq = event.Seq
		if event.Type == eventWorkingDirectoryChange {
			var payload struct {
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(event.Data, &payload) == nil && payload.Cwd != "" {
				result.cwd = payload.Cwd
			}
		}
		eventData = append(eventData, event.Data)
	}
	result.attachmentIDs = AttachmentIDs(eventData)
	return result, nil
}

// splitLogLines splits decoded log text into non-empty physical lines.
func splitLogLines(plain []byte) [][]byte {
	var lines [][]byte
	start := 0
	for index := 0; index <= len(plain); index++ {
		if index == len(plain) || plain[index] == '\n' {
			line := bytes.TrimRight(plain[start:index], "\r")
			if len(line) > 0 {
				lines = append(lines, line)
			}
			start = index + 1
		}
	}
	return lines
}

// rewriteCwdEventLine rewrites one event line whose working-directory/change
// data.cwd equals sourceCwd. Every other line — and every other event type — is
// returned unchanged, byte for byte.
func rewriteCwdEventLine(line []byte, sourceCwd, newCwd string) []byte {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(line, &envelope); err != nil {
		return line
	}
	var typ string
	if err := json.Unmarshal(envelope["type"], &typ); err != nil || typ != eventWorkingDirectoryChange {
		return line
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(envelope["data"], &data); err != nil {
		return line
	}
	var cwd string
	if err := json.Unmarshal(data["cwd"], &cwd); err != nil || cwd == "" {
		return line
	}
	if !sameCwd(cwd, sourceCwd) || sameCwd(cwd, newCwd) {
		return line
	}
	enc, err := json.Marshal(newCwd)
	if err != nil {
		return line
	}
	data["cwd"] = enc
	newData, err := json.Marshal(data)
	if err != nil {
		return line
	}
	envelope["data"] = newData
	rewritten, err := json.Marshal(envelope)
	if err != nil {
		return line
	}
	return rewritten
}

// contextEventLine renders the system/message event a cwd change injects. It
// has the same turn/step/message shape (and `surfaceOp:"append"`) as the
// message rows DSH writes.
func contextEventLine(seq, nowMillis int64, note string, turn int) ([]byte, error) {
	data, err := json.Marshal(map[string]any{
		"turn": turn,
		"step": 1,
		"message": map[string]any{
			"role": "system",
			"id":   newSessionID(),
			"content": []any{
				map[string]any{"type": "text", "text": note},
			},
			"source": map[string]any{"kind": "session-transfer"},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("session: encode context message: %w", err)
	}
	event := Event{
		Type:      eventSystemMessage,
		Seq:       seq,
		Time:      nowMillis,
		Data:      data,
		SurfaceOp: SplitSurface,
	}
	line, err := json.Marshal(event)
	if err != nil {
		return nil, fmt.Errorf("session: encode context event: %w", err)
	}
	return line, nil
}

// importPlan is a rewritten archive log ready to publish.
type importPlan struct {
	log        []byte
	sourceCwd  string
	cwdChanged bool
	lastSeq    int64
}

// planImportLog rewrites an archive's session log for a new session id and
// working directory and, when contextNote is non-empty, appends the context
// system/message event:
//
//   - the header id becomes newID;
//   - every cwd field that equals the session's source cwd becomes newCwd: the
//     header's cwd (when it is the source cwd) and the data.cwd of every
//     working-directory/change event naming the source cwd;
//   - every other event is copied byte for byte, and seq/time are untouched;
//   - the context event takes the next seq and nowMillis as its time.
//
// The log is re-encoded with its original encoding (zstd frames or plain jsonl)
// and deterministic framing, so importing the same archive twice yields the
// same bytes.
func planImportLog(logBytes []byte, encoding, sourceCwd, newID, newCwd string, nowMillis int64) (importPlan, error) {
	if err := validateEncoding(encoding); err != nil {
		return importPlan{}, err
	}
	newID = NormalizeSessionID(newID)
	if newID == "" {
		return importPlan{}, errors.New("session: new session id is required")
	}
	newCwd = normalizeCwd(newCwd)
	if newCwd == "" || !filepath.IsAbs(newCwd) {
		return importPlan{}, fmt.Errorf("%w: %q", ErrCwdInvalid, newCwd)
	}
	plain, err := DecodeLog(logBytes, encoding)
	if err != nil {
		return importPlan{}, err
	}
	lines := splitLogLines(plain)
	if len(lines) == 0 {
		return importPlan{}, errors.New("session: empty session log")
	}
	header, err := DecodeHeader(lines[0])
	if err != nil {
		return importPlan{}, err
	}
	resolvedSource := normalizeCwd(sourceCwd)
	if resolvedSource == "" {
		resolvedSource = normalizeCwd(header.Cwd)
	}
	changed := !sameCwd(resolvedSource, newCwd)
	// The header's cwd is the creation directory; rewrite it only when it is
	// the source cwd. A session that moved after creation keeps its creation
	// directory as history, while its newest cwd event carries the target cwd.
	if sameCwd(header.Cwd, resolvedSource) || (header.Cwd == "" && resolvedSource == "") {
		header.Cwd = newCwd
	}
	header.ID = newID
	encodedHeader, err := EncodeHeader(header)
	if err != nil {
		return importPlan{}, err
	}

	eventLines := make([][]byte, 0, len(lines))
	lastSeq := int64(-1)
	turn := 0
	for index := 1; index < len(lines); index++ {
		line := rewriteCwdEventLine(lines[index], resolvedSource, newCwd)
		eventLines = append(eventLines, line)
		// seq is untouched by the rewrite, so the last line's seq is the log's
		// last seq; the newest turn/start names the turn the context row carries.
		var fields struct {
			Type string          `json:"type"`
			Seq  int64           `json:"seq"`
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(line, &fields) != nil {
			continue
		}
		lastSeq = fields.Seq
		if fields.Type == eventTurnStart {
			var payload struct {
				Turn int `json:"turn"`
			}
			if json.Unmarshal(fields.Data, &payload) == nil && payload.Turn > turn {
				turn = payload.Turn
			}
		}
	}
	if changed {
		eventLine, err := contextEventLine(lastSeq+1, nowMillis, contextMessage(resolvedSource, newCwd), turn)
		if err != nil {
			return importPlan{}, err
		}
		eventLines = append(eventLines, eventLine)
		lastSeq++
	}
	encoded, err := encodeLogLines(encodedHeader, eventLines, encoding)
	if err != nil {
		return importPlan{}, err
	}
	return importPlan{
		log:        encoded,
		sourceCwd:  resolvedSource,
		cwdChanged: changed,
		lastSeq:    lastSeq,
	}, nil
}

// encodeLogLines re-encodes a rewritten log with its original encoding: the
// header alone in the first zstd frame and later frames carrying cut batches of
// at most 256 KiB plaintext, or plain jsonl.
func encodeLogLines(headerLine []byte, eventLines [][]byte, encoding string) ([]byte, error) {
	if encoding != "zstd" && encoding != "none" {
		return nil, fmt.Errorf("session: unsupported encoding %q", encoding)
	}
	var out bytes.Buffer
	if encoding == "zstd" {
		encoder, err := NewFrameEncoder()
		if err != nil {
			return nil, err
		}
		defer encoder.Close()
		// Header alone in the first frame, matching the store's own layout.
		out.Write(encoder.CompressFrame(append(append([]byte(nil), headerLine...), '\n')))
		const maxFramePlain = 256 << 10
		var batch bytes.Buffer
		flush := func() {
			if batch.Len() == 0 {
				return
			}
			out.Write(encoder.CompressFrame(batch.Bytes()))
			batch.Reset()
		}
		for _, line := range eventLines {
			batch.Write(line)
			batch.WriteByte('\n')
			if batch.Len() >= maxFramePlain {
				flush()
			}
		}
		flush()
		return out.Bytes(), nil
	}
	out.Write(headerLine)
	out.WriteByte('\n')
	for _, line := range eventLines {
		out.Write(line)
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}

// contextMessage is the cwd-change note injected on import.
func contextMessage(sourceCwd, cwd string) string {
	from := sourceCwd
	if from == "" {
		from = "(none)"
	}
	return fmt.Sprintf("session transferred, cwd changed from %s to %s", from, cwd)
}
