package knowledgesink

import (
	"bufio"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
)

// emptyMD5Hex is md5(""): the prefix hash of a source with zero bytes.
const emptyMD5Hex = "d41d8cd98f00b204e9800998ecf8427e"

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
// as processed. The read is streaming, and the prefix hashes used to verify old
// boundaries are captured from that same byte stream — never from a second read
// that could see different bytes.
type SourceSnapshot struct {
	Path      string
	Size      int64 // whole file size, including any incomplete tail
	Records   int
	Bytes     int64
	At        time.Time // newest record timestamp inside Bytes
	PrefixMD5 string    // md5(file[0:Bytes])

	prefixHashes map[int64]string // digests captured at requested offsets
}

// ReadSourceSnapshot parses a JSONL rollout: each complete line carrying a
// parseable RFC3339 timestamp is one record. Blank lines, lines without a
// timestamp, unparseable lines and a trailing partial line are not records and
// do not extend Bytes. prefixOffsets are boundaries whose prefix hash must be
// captured in the same pass (so verification cannot mix two reads).
func ReadSourceSnapshot(path string, prefixOffsets ...int64) (*SourceSnapshot, error) {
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
	if fi.IsDir() {
		return nil, fmt.Errorf("source %s is a directory, not a rollout file", path)
	}
	snap := &SourceSnapshot{Path: path, Size: fi.Size(), prefixHashes: map[int64]string{}}
	ph := newPrefixHasher(prefixOffsets)
	r := bufio.NewReaderSize(f, 256*1024)
	var offset int64
	for {
		line, rerr := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			ph.write(line)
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
						snap.prefixHashes[offset] = ph.digest()
						if snap.At.IsZero() || t.After(snap.At) {
							snap.At = t
						}
					}
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return nil, fmt.Errorf("read source %s: %w", path, rerr)
		}
	}
	for at, sum := range ph.out {
		if _, ok := snap.prefixHashes[at]; !ok {
			snap.prefixHashes[at] = sum
		}
	}
	snap.PrefixMD5 = snap.prefixHashes[snap.Bytes]
	if snap.PrefixMD5 == "" {
		// Empty (or record-less) source: the digest of the consumed zero bytes.
		snap.PrefixMD5 = ph.digest()
	}
	return snap, nil
}

// prefixHasher hashes one byte stream and captures digests at the requested
// offsets (md5 state is monotone, so a digest can be taken at any point).
type prefixHasher struct {
	h       hash.Hash
	off     int64
	pending []int64
	out     map[int64]string
}

func newPrefixHasher(offsets []int64) *prefixHasher {
	p := &prefixHasher{h: md5.New(), out: map[int64]string{}}
	seen := map[int64]bool{}
	for _, o := range offsets {
		if o < 0 || seen[o] {
			continue
		}
		seen[o] = true
		p.pending = append(p.pending, o)
	}
	sort.Slice(p.pending, func(i, j int) bool { return p.pending[i] < p.pending[j] })
	p.capture(0)
	return p
}

func (p *prefixHasher) capture(at int64) {
	p.out[at] = hex.EncodeToString(p.h.Sum(nil))
}

func (p *prefixHasher) digest() string {
	return hex.EncodeToString(p.h.Sum(nil))
}

func (p *prefixHasher) write(b []byte) {
	for len(b) > 0 {
		if len(p.pending) == 0 {
			p.h.Write(b)
			p.off += int64(len(b))
			return
		}
		next := p.pending[0]
		if next <= p.off {
			p.capture(next)
			p.pending = p.pending[1:]
			continue
		}
		n := next - p.off
		if n >= int64(len(b)) {
			p.h.Write(b)
			p.off += int64(len(b))
			return
		}
		p.h.Write(b[:n])
		p.off += n
		b = b[n:]
		p.capture(next)
		p.pending = p.pending[1:]
	}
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

// PrefixOK reports whether b still describes a prefix of this read. The answer
// comes from digests captured during the read, so it can never certify bytes
// that were not part of the snapshot.
func (s *SourceSnapshot) PrefixOK(b *SourceBoundary) bool {
	if s == nil || !b.valid() {
		return false
	}
	if b.Bytes > s.Size || b.Records > s.Records {
		return false
	}
	got := s.prefixHashes[b.Bytes]
	if b.Bytes == s.Bytes && s.PrefixMD5 != "" {
		got = s.PrefixMD5
	}
	if got == "" {
		return false
	}
	return strings.EqualFold(got, strings.TrimSpace(b.PrefixMD5))
}

// codexSourceSnapshot reads the rollout backing a codex runner session.
func codexSourceSnapshot(runnerSessionID string, prefixOffsets ...int64) (*SourceSnapshot, error) {
	path, err := codexRolloutPath(runnerSessionID)
	if err != nil {
		return nil, err
	}
	return ReadSourceSnapshot(path, prefixOffsets...)
}

// sourceSnapshotFor reads the append position for runners that have one.
func sourceSnapshotFor(opts Opts, runner, runnerSessionID string, prefixOffsets ...int64) (*SourceSnapshot, error) {
	if opts.SourceSnapshotFn != nil {
		return opts.SourceSnapshotFn(runner, runnerSessionID)
	}
	if isCodexRunner(runner) {
		return codexSourceSnapshot(runnerSessionID, prefixOffsets...)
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

// checkedPrefixOffsets / sunkPrefixOffsets request the prefix hashes the caller
// will verify, so Status and Run each answer from one consistent read.
func checkedPrefixOffsets(m *Manifest) []int64 {
	if m == nil || m.LastCheckedBoundary == nil || m.LastCheckedBoundary.Bytes < 0 {
		return nil
	}
	return []int64{m.LastCheckedBoundary.Bytes}
}

func sunkPrefixOffsets(m *Manifest) []int64 {
	if m == nil || m.LastSinkBoundary == nil || m.LastSinkBoundary.Bytes < 0 {
		return nil
	}
	return []int64{m.LastSinkBoundary.Bytes}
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
