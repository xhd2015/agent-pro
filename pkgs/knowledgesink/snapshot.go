package knowledgesink

import (
	"bufio"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
)

// SourceBoundary is a verified append position in an append-only source file.
//
// Records/Bytes/PrefixMD5 identify "how much of the file we have consumed":
// Bytes is the end offset of the last complete, parseable record and PrefixMD5
// hashes file[0:Bytes]. At is a reference time only — it is never used as a
// filter, because appends may carry timestamps earlier than the boundary.
type SourceBoundary struct {
	Records   int    `json:"records"`
	Bytes     int64  `json:"bytes"`
	PrefixMD5 string `json:"prefix_md5,omitempty"`
	At        string `json:"at,omitempty"` // RFC3339 local offset; reference only
}

func (b *SourceBoundary) valid() bool {
	return b != nil && b.Bytes >= 0 && strings.TrimSpace(b.PrefixMD5) != ""
}

// AdvancedFrom reports whether b covers more of the source than prev. A changed
// prefix hash counts as a new boundary even when size and count are unchanged.
func (b *SourceBoundary) AdvancedFrom(prev *SourceBoundary) bool {
	if b == nil {
		return false
	}
	if prev == nil {
		return true
	}
	return b.Records != prev.Records ||
		b.Bytes != prev.Bytes ||
		!strings.EqualFold(strings.TrimSpace(b.PrefixMD5), strings.TrimSpace(prev.PrefixMD5))
}

// SourceSnapshot is one read of an append-only source file. Records/Bytes stop
// at the last complete, parseable record: a half-written tail is never counted
// as processed. The read is streaming, so a very large rollout costs constant
// memory.
type SourceSnapshot struct {
	Path      string
	Size      int64 // whole file size, including any incomplete tail
	Records   int
	Bytes     int64
	At        time.Time // newest record timestamp inside Bytes
	PrefixMD5 string    // md5(file[0:Bytes])
}

// ReadSourceSnapshot parses a JSONL rollout: each complete line carrying a
// parseable RFC3339 timestamp is one record. Blank lines, lines without a
// timestamp, unparseable lines and a trailing partial line are not records and
// do not extend Bytes.
func ReadSourceSnapshot(path string) (*SourceSnapshot, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, os.ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	snap := &SourceSnapshot{Path: path, Size: fi.Size()}
	r := bufio.NewReaderSize(f, 256*1024)
	var offset int64
	for {
		line, rerr := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			offset += int64(len(line))
			body := strings.TrimSpace(string(line[:len(line)-1]))
			if body != "" {
				var row struct {
					Timestamp string `json:"timestamp"`
				}
				if json.Unmarshal([]byte(body), &row) == nil {
					if t, perr := time.Parse(time.RFC3339Nano, strings.TrimSpace(row.Timestamp)); perr == nil {
						snap.Records++
						snap.Bytes = offset
						if snap.At.IsZero() || t.After(snap.At) {
							snap.At = t
						}
					}
				}
			}
		}
		if rerr != nil {
			break // EOF (possibly mid-line): a partial tail is not processed
		}
	}
	if snap.Bytes > 0 {
		sum, herr := hashPrefix(path, snap.Bytes)
		if herr != nil {
			return nil, herr
		}
		snap.PrefixMD5 = sum
	}
	return snap, nil
}

// hashPrefix hashes the first n bytes of a file without loading it.
func hashPrefix(path string, n int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.CopyN(h, f, n); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Boundary snapshots the current position for persisting into the manifest.
func (s *SourceSnapshot) Boundary() *SourceBoundary {
	if s == nil {
		return nil
	}
	return &SourceBoundary{
		Records:   s.Records,
		Bytes:     s.Bytes,
		PrefixMD5: s.PrefixMD5,
		At:        FormatCursor(s.At),
	}
}

// PrefixOK reports whether b still describes a prefix of this file. The current
// snapshot's own hash answers the common case; an older boundary re-hashes just
// its prefix, so a rewritten record is always detected.
func (s *SourceSnapshot) PrefixOK(b *SourceBoundary) bool {
	if s == nil || !b.valid() {
		return false
	}
	if b.Bytes > s.Size || b.Records > s.Records {
		return false
	}
	if b.Bytes == s.Bytes && s.PrefixMD5 != "" {
		return strings.EqualFold(s.PrefixMD5, strings.TrimSpace(b.PrefixMD5))
	}
	sum, err := hashPrefix(s.Path, b.Bytes)
	if err != nil {
		return false
	}
	return strings.EqualFold(sum, strings.TrimSpace(b.PrefixMD5))
}

// codexSourceSnapshot reads the rollout backing a codex runner session.
func codexSourceSnapshot(runnerSessionID string) (*SourceSnapshot, error) {
	path, err := codexRolloutPath(runnerSessionID)
	if err != nil {
		return nil, err
	}
	return ReadSourceSnapshot(path)
}

// sourceSnapshotFor reads the append position for runners that have one.
func sourceSnapshotFor(opts Opts, runner, runnerSessionID string) (*SourceSnapshot, error) {
	if opts.SourceSnapshotFn != nil {
		return opts.SourceSnapshotFn(runner, runnerSessionID)
	}
	if isCodexRunner(runner) {
		return codexSourceSnapshot(runnerSessionID)
	}
	return nil, nil
}

func codexRolloutPath(runnerSessionID string) (string, error) {
	home, err := resolveCodexHome()
	if err != nil {
		return "", err
	}
	return codexsessions.Find(home, strings.TrimSpace(runnerSessionID))
}

// ContentScope is what one Run hands to the agent. It is derived from the sunk
// boundary only: checked answers "should we run", sunk answers "what content".
type ContentScope struct {
	FullReplay   bool   `json:"full_replay,omitempty"`
	Reason       string `json:"reason,omitempty"` // unverified | no-new-records
	FromRecord   int    `json:"from_record"`      // 1-based, inclusive
	ToRecord     int    `json:"to_record"`
	FromBytes    int64  `json:"from_bytes"`
	ToBytes      int64  `json:"to_bytes"`
	ReferenceAt  string `json:"reference_at,omitempty"` // not a filter
	DeltaRecords int    `json:"delta_records"`
}

// buildContentScope derives the delivered range from a trusted sunk boundary.
// Without one it replays everything and carries no time lower bound.
func buildContentScope(snap *SourceSnapshot, m *Manifest) *ContentScope {
	if snap == nil {
		return nil
	}
	out := &ContentScope{ToRecord: snap.Records, ToBytes: snap.Bytes}
	var sunk *SourceBoundary
	if m != nil {
		sunk = m.LastSinkBoundary
	}
	switch {
	case snap.PrefixOK(sunk):
		out.FromRecord = sunk.Records + 1
		out.FromBytes = sunk.Bytes
		out.ReferenceAt = strings.TrimSpace(sunk.At)
		out.DeltaRecords = snap.Records - sunk.Records
	case sunk != nil:
		// Boundary no longer describes a prefix (rewritten/truncated): the old
		// position is untrusted, so the whole source is delivered and no time
		// lower bound may be implied.
		out.FullReplay = true
		out.Reason = "unverified"
		out.FromRecord = 1
		out.DeltaRecords = snap.Records
	default:
		out.FullReplay = true
		out.FromRecord = 1
		out.DeltaRecords = snap.Records
	}
	if out.DeltaRecords < 0 {
		out.DeltaRecords = 0
	}
	if out.DeltaRecords == 0 {
		// Manual re-run of an already shipped snapshot: nothing new to hand over.
		out.FullReplay = true
		out.Reason = "no-new-records"
		out.FromRecord = 1
	}
	return out
}
