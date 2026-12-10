package knowledgesink

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rolloutRecord builds one JSONL record with a stable byte width per index so a
// test can rewrite a record in place without changing the file size.
func rolloutRecord(ts string, n int, kind string) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":%q,"n":%d}`, ts, kind, n)
}

func tsAt(second, frac int) string {
	return fmt.Sprintf("2026-12-09T11:55:%02d.%03d+08:00", second, frac)
}

func writeRollout(t *testing.T, path string, lines []string, trailingNewline bool) {
	t.Helper()
	body := strings.Join(lines, "\n")
	if trailingNewline {
		body += "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// sameInstant compares wall-clock instants so RFC3339Nano's trailing-zero
// trimming (.100 -> .1) does not make a test brittle.
func sameInstant(t *testing.T, got time.Time, want string) bool {
	t.Helper()
	w, err := ParseTime(want)
	if err != nil {
		t.Fatal(err)
	}
	return got.Equal(w)
}

func mustSnapshot(t *testing.T, path string) *SourceSnapshot {
	t.Helper()
	snap, err := ReadSourceSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func records(n int, secondStart int) []string {
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, rolloutRecord(tsAt(secondStart+i, 100), i+1, "event"))
	}
	return out
}

// A half-written tail must never be counted as processed; once completed it is
// picked up by the next read.
func TestReadSourceSnapshot_PartialTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	lines := records(2, 0)
	writeRollout(t, path, lines, false) // no trailing newline: last line incomplete
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"+`{"timestamp":"2026-12-09T11:55:02.100+08:00","type":"ev`), 0o644); err != nil {
		t.Fatal(err)
	}
	snap := mustSnapshot(t, path)
	if snap.Records != 2 {
		t.Fatalf("records=%d want 2 (partial tail must not count)\nbytes=%d size=%d", snap.Records, snap.Bytes, snap.Size)
	}
	if snap.Bytes != int64(len(strings.Join(lines, "\n")+"\n")) {
		t.Fatalf("bytes=%d want end of last complete record", snap.Bytes)
	}
	if !sameInstant(t, snap.At, tsAt(1, 100)) {
		t.Fatalf("At=%s want %s (partial tail timestamp must not be used)", FormatCursor(snap.At), tsAt(1, 100))
	}

	// Complete the tail: the next read must see it.
	completed := strings.Join(lines, "\n") + "\n" + rolloutRecord(tsAt(2, 100), 3, "event") + "\n"
	if err := os.WriteFile(path, []byte(completed), 0o644); err != nil {
		t.Fatal(err)
	}
	snap2 := mustSnapshot(t, path)
	if snap2.Records != 3 {
		t.Fatalf("records=%d want 3 after completing the tail", snap2.Records)
	}
	if !snap2.PrefixOK(snap.Boundary()) {
		t.Fatal("the old boundary must still describe a prefix after an append")
	}
}

func TestReadSourceSnapshot_SkipsUnparseableLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	lines := []string{
		rolloutRecord(tsAt(0, 100), 1, "event"),
		"not json",
		`{"type":"no-timestamp"}`,
		"",
		rolloutRecord(tsAt(3, 100), 4, "event"),
	}
	writeRollout(t, path, lines, true)
	snap := mustSnapshot(t, path)
	if snap.Records != 2 {
		t.Fatalf("records=%d want 2", snap.Records)
	}
	if snap.Bytes != int64(len(strings.Join(lines, "\n")+"\n")) {
		t.Fatalf("bytes=%d want whole file (last line is a valid record)", snap.Bytes)
	}
	if !sameInstant(t, snap.At, tsAt(3, 100)) {
		t.Fatalf("At=%s", FormatCursor(snap.At))
	}
}

// Same timestamp, same byte length, different content: the recorded prefix no
// longer describes the file, so it must not be trusted.
func TestPrefixOK_SameLengthRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	lines := records(5, 0)
	writeRollout(t, path, lines, true)
	snap := mustSnapshot(t, path)
	b := snap.Boundary()
	if !snap.PrefixOK(b) {
		t.Fatal("fresh boundary must verify")
	}

	rewritten := append([]string(nil), lines...)
	rewritten[2] = rolloutRecord(tsAt(2, 100), 3, "evenx") // same width, same ts
	if len(rewritten[2]) != len(lines[2]) {
		t.Fatalf("test rewrite changed width: %d vs %d", len(rewritten[2]), len(lines[2]))
	}
	writeRollout(t, path, rewritten, true)
	snap2 := mustSnapshot(t, path)
	if snap2.Size != snap.Size || snap2.Records != snap.Records {
		t.Fatalf("rewrite must keep size/records: %+v vs %+v", snap2, snap)
	}
	if snap2.PrefixOK(b) {
		t.Fatal("same-length rewrite must invalidate the boundary")
	}
	// Truncation is also untrusted.
	writeRollout(t, path, lines[:2], true)
	snap3 := mustSnapshot(t, path)
	if snap3.PrefixOK(b) {
		t.Fatal("truncated source must invalidate the boundary")
	}
}

func TestBoundaryAdvanced(t *testing.T) {
	b := &SourceBoundary{Records: 3, Bytes: 120, PrefixMD5: "aa"}
	if b.AdvancedFrom(b) {
		t.Fatal("identical boundary must not report advanced")
	}
	if !b.AdvancedFrom(nil) {
		t.Fatal("first boundary must report advanced")
	}
	// Format-only change of At is not an advance.
	reformatted := &SourceBoundary{Records: 3, Bytes: 120, PrefixMD5: "aa", At: "2026-12-09T11:55:01.1+08:00"}
	if reformatted.AdvancedFrom(b) {
		t.Fatal("At-only change must not count as advanced")
	}
	if !(&SourceBoundary{Records: 4, Bytes: 160, PrefixMD5: "aa"}).AdvancedFrom(b) {
		t.Fatal("more records must count as advanced")
	}
	if !(&SourceBoundary{Records: 3, Bytes: 120, PrefixMD5: "bb"}).AdvancedFrom(b) {
		t.Fatal("changed prefix hash must count as advanced")
	}
}

// The scheduler gate reads checked only: a shipped snapshot is sunk, one more
// record is behind, and an unverifiable checked position is behind (replay).
func TestStatusSnapshot_GateOnChecked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	lines := records(4, 0)
	writeRollout(t, path, lines, true)
	snap := mustSnapshot(t, path)

	m := &Manifest{
		Version:             1,
		MarcusSessionID:     "m1",
		Status:              statusIdle,
		LastSinkIndex:       0,
		LastCheckedBoundary: snap.Boundary(),
	}
	sunk := BuildStatusSnapshot(m, snap, true, "")
	if sunk.State != StateSunk || sunk.Enabled || IsAutoSinkable(sunk) {
		t.Fatalf("frozen snapshot: want sunk, got %+v", sunk)
	}

	if err := os.WriteFile(path, []byte(strings.Join(append(lines, rolloutRecord(tsAt(9, 100), 5, "event")), "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	grown := mustSnapshot(t, path)
	behind := BuildStatusSnapshot(m, grown, true, "")
	if behind.State != StateBehind || !behind.Enabled {
		t.Fatalf("one more record: want behind, got %+v", behind)
	}

	// Legacy manifest: timestamp but no position ⇒ behind exactly once.
	legacy := &Manifest{Version: 1, MarcusSessionID: "m1", Status: statusIdle, LastCheckedMaxMessageTimestamp: "2026-12-09 11:55:03 +0800 CST"}
	if got := BuildStatusSnapshot(legacy, grown, true, ""); got.State != StateBehind || !got.Enabled {
		t.Fatalf("legacy cursor: want behind, got %+v", got)
	}
}

// R6a: shipped at 10, rewrote record 5, checked advanced to 20 by a skip, then
// one record was appended. The scheduler must notice, and the content must be
// replayed in full — never resumed from checked (that would skip 11..20).
func TestContentScope_SunkOnlyAfterRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")

	shipped := records(10, 0)
	writeRollout(t, path, shipped, true)
	sunkSnap := mustSnapshot(t, path)

	grown := records(20, 0)
	grown[4] = rolloutRecord(tsAt(4, 100), 5, "evenx") // same ts/size rewrite of record 5
	writeRollout(t, path, grown, true)
	checkedSnap := mustSnapshot(t, path)

	manifest := &Manifest{
		Version:                        1,
		MarcusSessionID:                "m1",
		Status:                         statusIdle,
		LastSinkIndex:                  0,
		LastSinkAt:                     FormatTime(time.Now()),
		LastSinkBoundary:               sunkSnap.Boundary(),
		LastSinkMaxMessageTimestamp:    sunkSnap.Boundary().At,
		LastCheckedBoundary:            checkedSnap.Boundary(),
		LastCheckedMaxMessageTimestamp: checkedSnap.Boundary().At,
	}

	appended := append(append([]string(nil), grown...), rolloutRecord(tsAt(21, 100), 21, "event"))
	writeRollout(t, path, appended, true)
	snap := mustSnapshot(t, path)

	if got := BuildStatusSnapshot(manifest, snap, true, ""); got.State != StateBehind {
		t.Fatalf("scheduler must notice the appended record: %+v", got)
	}

	scope := buildContentScope(snap, manifest)
	if scope == nil {
		t.Fatal("nil scope")
	}
	if !scope.FullReplay || scope.Reason != "unverified" {
		t.Fatalf("sunk prefix is untrusted: want full replay, got %+v", scope)
	}
	if scope.FromRecord != 1 {
		t.Fatalf("must not resume from checked (record %d): %+v", scope.FromRecord, scope)
	}
	if scope.ReferenceAt != "" {
		t.Fatalf("full replay must not carry a time lower bound: %+v", scope)
	}
	prompt := AgentPrompt(PromptInput{
		MarcusSessionID: "m1", Runner: "codex-tty", RunnerSessionID: "c1", RunnerSessionDir: "/tmp/s",
		Scope: scope, SinkIndex: 1, ProposalPath: "/tmp/p.md", ResultJSONPath: "/tmp/r.json", CreateMR: true,
	})
	for _, want := range []string{"scope: full source", "no trusted prior position"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
	for _, banned := range []string{"since:", "reference time", "records 21..21"} {
		if strings.Contains(prompt, banned) {
			t.Fatalf("prompt must not contain %q:\n%s", banned, prompt)
		}
	}

	// After the replay run the position is trusted again and the source is sunk.
	manifest.LastCheckedBoundary = snap.Boundary()
	manifest.LastCheckedMaxMessageTimestamp = snap.Boundary().At
	if got := BuildStatusSnapshot(manifest, snap, true, ""); got.State != StateSunk {
		t.Fatalf("after replay: want sunk, got %+v", got)
	}
}

// R7a: a trusted sunk position (.800) stays a position even when the next
// append carries an earlier clock (.700).
func TestContentScope_OutOfOrderAppendUsesPositions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	base := records(20, 0)
	writeRollout(t, path, base, true)
	sunkSnap := mustSnapshot(t, path)
	if !sameInstant(t, sunkSnap.At, tsAt(19, 100)) {
		t.Fatalf("setup: At=%s", FormatCursor(sunkSnap.At))
	}

	appended := append(append([]string(nil), base...), rolloutRecord(tsAt(5, 050), 21, "event")) // earlier clock
	writeRollout(t, path, appended, true)
	snap := mustSnapshot(t, path)

	manifest := &Manifest{
		Version:             1,
		MarcusSessionID:     "m1",
		Status:              statusIdle,
		LastSinkAt:          FormatTime(time.Now()),
		LastSinkBoundary:    sunkSnap.Boundary(),
		LastCheckedBoundary: sunkSnap.Boundary(),
	}
	if got := BuildStatusSnapshot(manifest, snap, true, ""); got.State != StateBehind {
		t.Fatalf("scheduler must notice the out-of-order append: %+v", got)
	}
	scope := buildContentScope(snap, manifest)
	if scope.FullReplay || scope.FromRecord != 21 || scope.ToRecord != 21 {
		t.Fatalf("want records 21..21, got %+v", scope)
	}
	if scope.DeltaRecords != 1 {
		t.Fatalf("delta=%d want 1", scope.DeltaRecords)
	}
	prompt := AgentPrompt(PromptInput{
		MarcusSessionID: "m1", Runner: "codex-tty", RunnerSessionID: "c1", RunnerSessionDir: "/tmp/s",
		Scope: scope, SinkIndex: 2, ProposalPath: "/tmp/p.md", ResultJSONPath: "/tmp/r.json", CreateMR: true,
	})
	for _, want := range []string{"records 21..21", "reference time:", "not a filter"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "since:") {
		t.Fatalf("prompt must not carry a time lower bound:\n%s", prompt)
	}
}

func TestContentScope_NoNewRecordsManualRerun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeRollout(t, path, records(3, 0), true)
	snap := mustSnapshot(t, path)
	manifest := &Manifest{Version: 1, MarcusSessionID: "m1", Status: statusIdle, LastSinkBoundary: snap.Boundary(), LastSinkAt: FormatTime(time.Now())}
	scope := buildContentScope(snap, manifest)
	if !scope.FullReplay || scope.Reason != "no-new-records" {
		t.Fatalf("want no-new-records replay, got %+v", scope)
	}
	prompt := AgentPrompt(PromptInput{
		MarcusSessionID: "m1", Runner: "codex-tty", RunnerSessionID: "c1", RunnerSessionDir: "/tmp/s",
		Scope: scope, SinkIndex: 3, ProposalPath: "/tmp/p.md", ResultJSONPath: "/tmp/r.json", CreateMR: true,
	})
	if !strings.Contains(prompt, "manual re-run") {
		t.Fatalf("prompt should announce a manual re-run:\n%s", prompt)
	}
}

// A legacy manifest has no verified position: the first Run replays everything,
// then the next status is stable.
func TestLegacyManifest_FullReplayThenStable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeRollout(t, path, records(6, 0), true)
	snap := mustSnapshot(t, path)

	var legacy Manifest
	if err := json.Unmarshal([]byte(`{"version":1,"marcus_session_id":"m1","status":"idle","last_sink_at":"2026-12-09 11:55:03 +0800 CST","last_sink_max_message_timestamp":"2026-12-09 11:55:02 +0800 CST","last_checked_max_message_timestamp":"2026-12-09 11:55:05 +0800 CST"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.LastCheckedBoundary != nil || legacy.LastSinkBoundary != nil {
		t.Fatalf("legacy manifest must have no boundaries: %+v", legacy)
	}
	if got := BuildStatusSnapshot(&legacy, snap, true, ""); got.State != StateBehind {
		t.Fatalf("legacy: want behind (unverifiable), got %+v", got)
	}
	scope := buildContentScope(snap, &legacy)
	if !scope.FullReplay || scope.FromRecord != 1 {
		t.Fatalf("legacy: want full replay from record 1, got %+v", scope)
	}
	if scope.ReferenceAt != "" {
		t.Fatalf("legacy replay must not imply a time lower bound: %+v", scope)
	}

	legacy.LastCheckedBoundary = snap.Boundary()
	legacy.LastCheckedMaxMessageTimestamp = snap.Boundary().At
	if got := BuildStatusSnapshot(&legacy, snap, true, ""); got.State != StateSunk {
		t.Fatalf("after migration: want sunk, got %+v", got)
	}
}

// An empty source is ready but never sinkable; the first append makes it ready
// and sinkable. records=0 must be a legal value, not "unknown".
func TestStatusSnapshot_EmptySource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeRollout(t, path, nil, false)
	snap := mustSnapshot(t, path)
	if snap.Records != 0 || snap.Bytes != 0 {
		t.Fatalf("empty source: %+v", snap)
	}
	if snap.PrefixMD5 != emptyMD5Hex {
		t.Fatalf("empty source hash=%q want md5(\"\")", snap.PrefixMD5)
	}
	fresh := &Manifest{Version: 1, MarcusSessionID: "m1", Status: statusIdle}
	if got := BuildStatusSnapshot(fresh, snap, true, ""); got.State != StateReady || got.Enabled {
		t.Fatalf("empty source: want ready+disabled, got %+v", got)
	}
	if got := BuildStatusSnapshot(nil, snap, true, ""); got.Enabled {
		t.Fatalf("nil manifest + empty source must not be sinkable: %+v", got)
	}
	writeRollout(t, path, records(1, 0), true)
	snap = mustSnapshot(t, path)
	if got := BuildStatusSnapshot(fresh, snap, true, ""); got.State != StateReady || !got.Enabled {
		t.Fatalf("after first record: want ready+sinkable, got %+v", got)
	}
}

// R6b: the scheduler may find checked unverifiable while sunk is still trusted.
// It must re-run, and the content must still start at the trusted sunk position.
func TestContentScope_CheckedUntrustedSunkTrusted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	base := records(10, 0)
	writeRollout(t, path, base, true)
	sunkSnap := mustSnapshot(t, path)

	// checked claims a longer prefix than the file now has (truncated source).
	manifest := &Manifest{
		Version:          1,
		MarcusSessionID:  "m1",
		Status:           statusIdle,
		LastSinkAt:       FormatTime(time.Now()),
		LastSinkBoundary: sunkSnap.Boundary(),
		LastCheckedBoundary: &SourceBoundary{
			Records:   99,
			Bytes:     1 << 20,
			PrefixMD5: "deadbeef",
		},
	}
	snap := mustSnapshot(t, path)
	if got := BuildStatusSnapshot(manifest, snap, true, ""); got.State != StateBehind {
		t.Fatalf("checked untrusted must re-run: %+v", got)
	}
	// Nothing new yet: the re-run must not claim "sunk" and must not skip content.
	scope := buildContentScope(snap, manifest)
	if !scope.FullReplay || scope.Reason != "no-new-records" {
		t.Fatalf("zero delta must replay the source, got %+v", scope)
	}

	// With new records the range still starts at the trusted sunk position, never
	// at the (untrusted) checked one.
	grown := append(append([]string(nil), base...), records(5, 10)...)
	writeRollout(t, path, grown, true)
	snap2 := mustSnapshot(t, path)
	if got := BuildStatusSnapshot(manifest, snap2, true, ""); got.State != StateBehind {
		t.Fatalf("new records must be behind: %+v", got)
	}
	scope = buildContentScope(snap2, manifest)
	if scope.FullReplay || scope.FromRecord != 11 || scope.ToRecord != 15 {
		t.Fatalf("want records 11..15 from sunk, got %+v", scope)
	}
	if scope.DeltaRecords != 5 {
		t.Fatalf("delta=%d want 5", scope.DeltaRecords)
	}
}

func TestCursorFormats(t *testing.T) {
	local := time.Date(2026, 12, 9, 11, 55, 37, 359000000, time.FixedZone("CST", 8*3600))
	if got := FormatTime(local); got != "2026-12-09T11:55:37+08:00" {
		t.Fatalf("FormatTime=%q", got)
	}
	if got := FormatCursor(local); got != "2026-12-09T11:55:37.359+08:00" {
		t.Fatalf("FormatCursor=%q", got)
	}
	if got := FormatCursor(time.Date(2026, 12, 9, 11, 55, 37, 0, time.FixedZone("CST", 8*3600))); got != "2026-12-09T11:55:37+08:00" {
		t.Fatalf("FormatCursor whole second=%q", got)
	}
	for _, in := range []string{
		"2026-12-09T11:55:37.359+08:00",
		"2026-12-09T03:55:37.359Z",
		"2026-12-09T11:55:37+08:00",
		"2026-12-09 11:55:37 +0800 CST",
	} {
		if _, err := ParseTime(in); err != nil {
			t.Fatalf("ParseTime(%q): %v", in, err)
		}
	}
	if _, err := ParseTime("nonsense"); err == nil {
		t.Fatal("ParseTime must reject garbage")
	}
}

// Run hands the agent the scope derived from sunk, and reports whether the
// stored boundary actually advanced.
func TestRunShowPrompt_ScopeAndCursor(t *testing.T) {
	state := t.TempDir()
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	base := records(4, 0)
	writeRollout(t, path, base, true)
	baseSnap := mustSnapshot(t, path)

	sessionDir := SessionDir(state, "m1")
	if err := WriteManifest(sessionDir, &Manifest{
		Version:             1,
		MarcusSessionID:     "m1",
		Status:              statusIdle,
		LastSinkIndex:       0,
		LastSinkAt:          FormatTime(time.Now()),
		LastSinkBoundary:    baseSnap.Boundary(),
		LastCheckedBoundary: baseSnap.Boundary(),
	}); err != nil {
		t.Fatal(err)
	}

	opts := Opts{
		StateDir:            state,
		HubDir:              filepath.Join(t.TempDir(), "hub"),
		SessionID:           "m1",
		ShowPrompt:          true,
		CreateMR:            true,
		SkipSessionDirProbe: true,
		ResolveFn:           func(string) (string, string, error) { return "codex-tty", "c1", nil },
		ResolveSessionDirFn: func(string, string) (string, error) { return dir, nil },
		SourceSnapshotFn:    func(string, string) (*SourceSnapshot, error) { return ReadSourceSnapshot(path) },
	}
	res, err := Run(context.Background(), opts)
	if err != nil || res == nil || !res.OK {
		t.Fatalf("run: %+v err=%v", res, err)
	}
	if !strings.Contains(res.Prompt, "manual re-run") {
		t.Fatalf("frozen source: prompt must announce the manual re-run:\n%s", res.Prompt)
	}
	if strings.Contains(res.Prompt, "since:") {
		t.Fatalf("prompt must not carry a time lower bound:\n%s", res.Prompt)
	}

	// One appended record: the scope is positional and the cursor will advance.
	appended := append(append([]string(nil), base...), rolloutRecord(tsAt(3, 050), 5, "event")) // earlier clock
	writeRollout(t, path, appended, true)
	res2, err := Run(context.Background(), opts)
	if err != nil || res2 == nil || !res2.OK {
		t.Fatalf("run2: %+v err=%v", res2, err)
	}
	if !strings.Contains(res2.Prompt, "records 5..5") {
		t.Fatalf("want positional scope records 5..5:\n%s", res2.Prompt)
	}
	if res2.Scope == nil || res2.Scope.DeltaRecords != 1 {
		t.Fatalf("delta=%+v", res2.Scope)
	}
	if res2.SourceRecords != 5 {
		t.Fatalf("source_records=%d", res2.SourceRecords)
	}
}

// A source path that cannot be read must be an error, never an empty snapshot.
func TestReadSourceSnapshot_ReadErrors(t *testing.T) {
	if _, err := ReadSourceSnapshot(t.TempDir()); err == nil {
		t.Fatal("a directory must not read as an empty rollout")
	}
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeRollout(t, path, records(5, 0), true)
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0o644)
	if _, err := ReadSourceSnapshot(path); err == nil {
		t.Fatal("an unreadable rollout must return an error, not zero records")
	}
}

// Prefix verification must answer from the read that produced the metadata: a
// rewrite after the read can neither flip a genuine prefix to "changed" nor
// certify bytes that were never part of the snapshot.
func TestPrefixOK_AnswersFromTheSameRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	lines := records(6, 0)
	writeRollout(t, path, lines, true)

	prefixBytes := int64(len(strings.Join(lines[:3], "\n") + "\n"))
	snap := mustSnapshotWith(path, prefixBytes)
	full := snap.Boundary()
	part := &SourceBoundary{Records: 3, Bytes: prefixBytes, PrefixMD5: snap.prefixHashes[prefixBytes]}
	if part.PrefixMD5 == "" {
		t.Fatal("read must capture the requested prefix hash")
	}
	if !snap.PrefixOK(part) || !snap.PrefixOK(full) {
		t.Fatal("a genuine prefix must verify")
	}

	// Same size, different content, after the read.
	rewritten := append([]string(nil), lines...)
	rewritten[1] = rolloutRecord(tsAt(1, 100), 2, "evenx") // inside the verified prefix
	writeRollout(t, path, rewritten, true)

	if !snap.PrefixOK(part) {
		t.Fatal("verification must use the captured bytes, not a fresh read")
	}
	fresh := mustSnapshotWith(path, prefixBytes)
	if fresh.PrefixOK(part) {
		t.Fatal("a fresh read must detect the rewrite")
	}
	if snap.PrefixMD5 == fresh.PrefixMD5 {
		t.Fatal("rewrite must change the full-file hash")
	}
}

func mustSnapshotWith(path string, prefixes ...int64) *SourceSnapshot {
	snap, err := ReadSourceSnapshot(path, prefixes...)
	if err != nil {
		panic(err)
	}
	return snap
}

// A lost position must not be reported as sunk; a verified empty source may be.
func TestStatusSnapshot_EmptySourceHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeRollout(t, path, nil, false)
	snap := mustSnapshot(t, path)

	lost := &Manifest{
		Version:             1,
		MarcusSessionID:     "m1",
		Status:              statusIdle,
		LastSinkAt:          FormatTime(time.Now()),
		LastCheckedBoundary: &SourceBoundary{Records: 5, Bytes: 300, PrefixMD5: "deadbeef"},
	}
	got := BuildStatusSnapshot(lost, snap, true, "")
	if got.State == StateSunk || got.Enabled || IsAutoSinkable(got) {
		t.Fatalf("a lost position must not be sunk or sinkable: %+v", got)
	}

	zero := &Manifest{
		Version:             1,
		MarcusSessionID:     "m1",
		Status:              statusIdle,
		LastCheckedBoundary: &SourceBoundary{Records: 0, Bytes: 0, PrefixMD5: emptyMD5Hex},
	}
	if got := BuildStatusSnapshot(zero, snap, true, ""); got.State != StateSunk || got.Enabled {
		t.Fatalf("a verified empty source is sunk: %+v", got)
	}
}

// The Status entry point (not just the helper) must surface an unreadable source.
func TestStatus_UnreadableCodexSourceUnavailable(t *testing.T) {
	state := t.TempDir()
	sessionDir := SessionDir(state, "m1")
	if err := WriteManifest(sessionDir, &Manifest{
		Version:             1,
		MarcusSessionID:     "m1",
		Status:              statusIdle,
		LastSinkAt:          FormatTime(time.Now()),
		LastCheckedBoundary: &SourceBoundary{Records: 5, Bytes: 300, PrefixMD5: "deadbeef"},
	}); err != nil {
		t.Fatal(err)
	}
	res, err := Status(context.Background(), Opts{
		StateDir:  state,
		SessionID: "m1",
		ResolveFn: func(string) (string, string, error) { return "codex-tty", "c1", nil },
		SourceSnapshotFn: func(string, string) (*SourceSnapshot, error) {
			return nil, os.ErrPermission
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Sink == nil || res.Sink.State != StateUnavailable || res.Sink.Enabled || IsAutoSinkable(res.Sink) {
		t.Fatalf("unreadable source must be unavailable, got %+v", res.Sink)
	}
	if !strings.Contains(res.Sink.Help, "source unavailable") {
		t.Fatalf("help must name the failure: %q", res.Sink.Help)
	}
}
