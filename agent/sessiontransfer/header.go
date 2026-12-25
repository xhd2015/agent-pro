package sessiontransfer

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xhd2015/dot-pkgs/go-pkgs/pathfmt"
)

// SessionPrefix starts every canonical DeepSeek Harness session id.
const SessionPrefix = "session-"

// NormalizeSessionID prefixes a bare UUID the way DSH mints ids. Ids that
// already carry the canonical prefix are returned unchanged.
func NormalizeSessionID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if strings.HasPrefix(id, SessionPrefix) {
		return id
	}
	return SessionPrefix + id
}

// newSessionID returns a random lowercase UUID v4 string, minted the way
// dsh-go's session package mints an id.
func newSessionID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// crypto/rand is effectively infallible here; stay useful if it is not.
		binary.BigEndian.PutUint64(raw[0:8], uint64(time.Now().UnixNano()))
		binary.BigEndian.PutUint64(raw[8:16], uint64(os.Getpid()))
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	return fmt.Sprintf(
		"%x-%x-%x-%x-%x",
		raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16],
	)
}

// Header is the first line of a DeepSeek Harness session log: the JSON wire
// form every reader (Node dsh, dsh-go) writes and reads.
type Header struct {
	Type            string `json:"type"`
	Version         int    `json:"version"`
	ID              string `json:"id"`
	CreatedAt       int64  `json:"createdAt"`
	Cwd             string `json:"cwd,omitempty"`
	ParentSession   string `json:"parentSession,omitempty"`
	IsSeeded        bool   `json:"isSeeded"`
	DelegationDepth int    `json:"delegationDepth"`
	AgentPreset     string `json:"agentPreset,omitempty"`
	Origin          string `json:"origin,omitempty"`
}

// SurfaceOp is one DeepSeek Harness surface marker: either the literal
// "append" or a {op:"replace", startSeq, endSeq} range.
type SurfaceOp struct {
	Replace  bool
	StartSeq int64
	EndSeq   int64
}

// SplitSurface is the op DSH writes onto ordinary appended surface events.
var SplitSurface = &SurfaceOp{}

// IsReplace reports whether this op replaces an existing surface range.
func (op *SurfaceOp) IsReplace() bool { return op != nil && op.Replace }

// MarshalJSON emits the exact DSH wire form.
func (op *SurfaceOp) MarshalJSON() ([]byte, error) {
	if op == nil {
		return []byte("null"), nil
	}
	if op.Replace {
		return json.Marshal(map[string]any{
			"op":       "replace",
			"startSeq": op.StartSeq,
			"endSeq":   op.EndSeq,
		})
	}
	return []byte(`"append"`), nil
}

// UnmarshalJSON accepts both DSH surface marker forms.
func (op *SurfaceOp) UnmarshalJSON(raw []byte) error {
	if len(raw) == 0 || string(raw) == "null" {
		*op = SurfaceOp{}
		return nil
	}
	if raw[0] == '"' {
		var kind string
		if err := json.Unmarshal(raw, &kind); err != nil {
			return err
		}
		if kind != "append" {
			return fmt.Errorf("session: unsupported surfaceOp %q", kind)
		}
		*op = SurfaceOp{}
		return nil
	}
	var value struct {
		Op       string `json:"op"`
		StartSeq int64  `json:"startSeq"`
		EndSeq   int64  `json:"endSeq"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if value.Op != "replace" {
		return fmt.Errorf("session: unsupported surfaceOp object %q", value.Op)
	}
	*op = SurfaceOp{Replace: true, StartSeq: value.StartSeq, EndSeq: value.EndSeq}
	return nil
}

// Event is one durable session event in wire form. The envelope is fixed:
// type, seq, time, data, and the optional surfaceOp, sourceEventSeqs and
// ignorable fields.
type Event struct {
	Type            string          `json:"type"`
	Seq             int64           `json:"seq"`
	Time            int64           `json:"time"`
	Data            json.RawMessage `json:"data"`
	SurfaceOp       *SurfaceOp      `json:"surfaceOp,omitempty"`
	SourceEventSeqs []int64         `json:"sourceEventSeqs,omitempty"`
	Ignorable       bool            `json:"ignorable,omitempty"`
}

var headerKeys = map[string]bool{
	"type": true, "version": true, "id": true, "createdAt": true,
	"cwd": true, "parentSession": true, "isSeeded": true, "origin": true,
	"delegationDepth": true, "agentPreset": true,
}

// DecodeHeader parses and validates one physical header line.
func DecodeHeader(raw []byte) (Header, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Header{}, fmt.Errorf("session: malformed header: %w", err)
	}
	for key := range fields {
		if !headerKeys[key] {
			return Header{}, fmt.Errorf("session: unsupported header field %q", key)
		}
	}
	for _, key := range []string{"type", "version", "id", "createdAt", "isSeeded", "delegationDepth"} {
		if _, ok := fields[key]; !ok {
			return Header{}, fmt.Errorf("session: header is missing required field %q", key)
		}
	}
	var header Header
	if err := json.Unmarshal(raw, &header); err != nil {
		return Header{}, fmt.Errorf("session: malformed header: %w", err)
	}
	if header.Type != "session" {
		return Header{}, fmt.Errorf("session: %q is not a session header", header.Type)
	}
	if header.ID == "" {
		return Header{}, fmt.Errorf("session: header has an empty id")
	}
	if header.CreatedAt < 0 {
		return Header{}, fmt.Errorf("session: header createdAt must not be negative")
	}
	if header.DelegationDepth < 0 {
		return Header{}, fmt.Errorf("session: header delegationDepth must not be negative")
	}
	header.Cwd = pathfmt.ExpandHome(header.Cwd)
	if header.Cwd != "" && !filepath.IsAbs(header.Cwd) {
		return Header{}, fmt.Errorf("session: header cwd %q is not absolute", header.Cwd)
	}
	if header.Origin != "" && header.Origin != "subagent" {
		return Header{}, fmt.Errorf("session: unsupported header origin %q", header.Origin)
	}
	return header, nil
}

// EncodeHeader marshals one physical header line.
func EncodeHeader(header Header) ([]byte, error) {
	stored := header
	stored.Cwd = pathfmt.FoldHome(header.Cwd)
	return json.Marshal(stored)
}

var envelopeKeys = map[string]bool{
	"type": true, "seq": true, "time": true, "data": true,
	"surfaceOp": true, "sourceEventSeqs": true, "ignorable": true,
}

// DecodeEvent parses and validates one physical event envelope.
func DecodeEvent(raw []byte, expectedSeq int64) (Event, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Event{}, fmt.Errorf("session: malformed event: %w", err)
	}
	for key := range fields {
		if !envelopeKeys[key] {
			return Event{}, fmt.Errorf("session: unsupported event envelope field %q", key)
		}
	}
	if _, ok := fields["data"]; !ok {
		return Event{}, fmt.Errorf("session: event at seq %d has no data", expectedSeq)
	}
	var event Event
	if err := json.Unmarshal(raw, &event); err != nil {
		return Event{}, fmt.Errorf("session: malformed event: %w", err)
	}
	if event.Type == "" {
		return Event{}, fmt.Errorf("session: event at seq %d has an empty type", expectedSeq)
	}
	if event.Seq != expectedSeq {
		return Event{}, fmt.Errorf("session: event seq %d is not contiguous (want %d)", event.Seq, expectedSeq)
	}
	if event.Seq < 0 {
		return Event{}, fmt.Errorf("session: event seq must not be negative")
	}
	return event, nil
}

// normalizeCwd expands a leading "~" and trims surrounding space while leaving
// an absolute path otherwise as written.
func normalizeCwd(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	return pathfmt.ExpandHome(cwd)
}

// sameCwd reports whether two cwd spellings name the same directory.
func sameCwd(a, b string) bool {
	return filepath.Clean(normalizeCwd(a)) == filepath.Clean(normalizeCwd(b))
}
