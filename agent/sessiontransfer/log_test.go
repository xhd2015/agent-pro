package sessiontransfer

import (
	"bytes"
	"encoding/json"
	"github.com/xhd2015/agent-pro/agent/dsh/sessionformat"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectLogReadsIdentityCwdAndAttachments(t *testing.T) {
	attachmentOne := "sha256:" + strings.Repeat("aa", 32)
	attachmentTwo := "sha256:" + strings.Repeat("bb", 32)
	header := testHeader("session-abc", "/tmp/proj")
	for _, encoding := range []string{"zstd", "none"} {
		logBytes := testLog(t, encoding, header,
			testEventLine(t, "turn/start", 0, map[string]any{"turn": 2}),
			testEventLine(t, "user/message", 1, map[string]any{"turn": 2, "step": 1}),
			testEventLine(t, "working-directory/change", 2, map[string]any{"cwd": "/tmp/other"}),
			testEventLine(t, "working-directory/change", 3, map[string]any{"cwd": "/tmp/final"}),
			testEventLine(t, "tool/result", 4, map[string]any{"turn": 2, "text": attachmentOne + " " + attachmentTwo + " " + attachmentOne}),
		)
		inspect, err := inspectLog(logBytes, encoding)
		if err != nil {
			t.Fatalf("%s: inspectLog: %v", encoding, err)
		}
		if inspect.id != "session-abc" {
			t.Fatalf("%s: id = %q", encoding, inspect.id)
		}
		if inspect.cwd != "/tmp/final" {
			t.Fatalf("%s: cwd = %q, want the newest change event's", encoding, inspect.cwd)
		}
		if inspect.lastSeq != 4 {
			t.Fatalf("%s: lastSeq = %d, want 4", encoding, inspect.lastSeq)
		}
		if len(inspect.attachmentIDs) != 2 || inspect.attachmentIDs[0] != attachmentOne || inspect.attachmentIDs[1] != attachmentTwo {
			t.Fatalf("%s: attachmentIDs = %v", encoding, inspect.attachmentIDs)
		}
	}
	// A log without change events keeps the header cwd.
	plain := testLog(t, "none", testHeader("session-nochange", "/tmp/here"), testEventLine(t, "turn/start", 0, map[string]any{"turn": 1}))
	inspect, err := inspectLog(plain, "none")
	if err != nil {
		t.Fatalf("inspect no-change: %v", err)
	}
	if inspect.cwd != "/tmp/here" {
		t.Fatalf("no-change cwd = %q", inspect.cwd)
	}
	// A seq gap is refused like the store's own reader refuses it.
	gap := testLog(t, "none", header, testEventLine(t, "turn/start", 3, map[string]any{"turn": 1}))
	if _, err := inspectLog(gap, "none"); err == nil {
		t.Fatal("seq gap was accepted")
	}
	if _, err := inspectLog(nil, "none"); err == nil {
		t.Fatal("empty log was accepted")
	}
	if _, err := inspectLog(nil, "gzip"); err == nil {
		t.Fatal("unknown encoding was accepted")
	}
}

func TestPlanImportLogRewritesIdentityCwdAndAppendsContext(t *testing.T) {
	header := testHeader("session-src", "/tmp/proj")
	userData := map[string]any{
		"turn": 2, "step": 1,
		"message": map[string]any{"role": "user", "id": "m1", "content": []any{map[string]any{"type": "text", "text": "hello"}}},
	}
	original := testLog(t, "zstd", header,
		testEventLine(t, "turn/start", 0, map[string]any{"turn": 2}),
		testEventLine(t, "user/message", 1, userData),
		testEventLine(t, "working-directory/change", 2, map[string]any{"cwd": "/tmp/old"}),
	)
	nowMillis := int64(1800000000000)
	plan, err := planImportLog(original, "zstd", "/tmp/old", "session-new", "/tmp/new", nowMillis)
	if err != nil {
		t.Fatalf("planImportLog: %v", err)
	}
	if !plan.cwdChanged || plan.sourceCwd != "/tmp/old" {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.lastSeq != 3 {
		t.Fatalf("lastSeq = %d, want 3 (two events + context)", plan.lastSeq)
	}
	// The reserved rewrite (everything before the event the core mints with a
	// fresh message id) is the same bytes on a second run.
	again, err := planImportLog(original, "zstd", "/tmp/old", "session-new", "/tmp/new", nowMillis)
	if err != nil {
		t.Fatalf("second planImportLog: %v", err)
	}
	planPlain, err := sessionformat.DecodeLog(plan.log, "zstd")
	if err != nil {
		t.Fatalf("sessionformat.DecodeLog plan: %v", err)
	}
	againPlain, err := sessionformat.DecodeLog(again.log, "zstd")
	if err != nil {
		t.Fatalf("sessionformat.DecodeLog again: %v", err)
	}
	planLines := splitLogLines(planPlain)
	againLines := splitLogLines(againPlain)
	if len(planLines) != len(againLines) {
		t.Fatalf("line count differs: %d vs %d", len(planLines), len(againLines))
	}
	for index := 0; index < len(planLines)-1; index++ {
		if !bytes.Equal(planLines[index], againLines[index]) {
			t.Fatalf("line %d is not deterministic", index)
		}
	}
	// The rewritten log decodes through the same codec.
	inspect, err := inspectLog(plan.log, "zstd")
	if err != nil {
		t.Fatalf("inspect rewritten: %v", err)
	}
	if inspect.id != "session-new" || inspect.cwd != "/tmp/new" || inspect.lastSeq != 3 {
		t.Fatalf("inspect rewritten = %+v", inspect)
	}
	// The header's creation cwd is history: it was not the source cwd, so it stays.
	if inspect.header.Cwd != "/tmp/proj" {
		t.Fatalf("header cwd = %q, want the creation cwd", inspect.header.Cwd)
	}
	plain, err := sessionformat.DecodeLog(plan.log, "zstd")
	if err != nil {
		t.Fatalf("sessionformat.DecodeLog: %v", err)
	}
	lines := splitLogLines(plain)
	originalPlain, err := sessionformat.DecodeLog(original, "zstd")
	if err != nil {
		t.Fatalf("sessionformat.DecodeLog original: %v", err)
	}
	originalLines := splitLogLines(originalPlain)
	if len(lines) != len(originalLines)+1 {
		t.Fatalf("lines = %d, want %d", len(lines), len(originalLines)+1)
	}
	// A non-cwd event is copied byte for byte.
	if !bytes.Equal(lines[2], originalLines[2]) {
		t.Fatalf("user/message changed: %s -> %s", originalLines[2], lines[2])
	}
	cwdEvent, err := sessionformat.DecodeEvent(lines[3], 2)
	if err != nil {
		t.Fatalf("decode cwd event: %v", err)
	}
	var cwdPayload struct {
		Cwd string `json:"cwd"`
	}
	if err := json.Unmarshal(cwdEvent.Data, &cwdPayload); err != nil {
		t.Fatalf("decode cwd payload: %v", err)
	}
	if cwdEvent.Type != "working-directory/change" || cwdPayload.Cwd != "/tmp/new" {
		t.Fatalf("cwd event = %+v %q", cwdEvent, cwdPayload.Cwd)
	}
	// The context event is last, on seq 3, dated now, with append surface op.
	contextEvent, err := sessionformat.DecodeEvent(lines[4], 3)
	if err != nil {
		t.Fatalf("decode context event: %v", err)
	}
	if contextEvent.Type != "system/message" || contextEvent.Time != nowMillis {
		t.Fatalf("context event = %+v", contextEvent)
	}
	if contextEvent.SurfaceOp == nil || contextEvent.SurfaceOp.IsReplace() {
		t.Fatalf("context event surfaceOp = %+v, want append", contextEvent.SurfaceOp)
	}
	var payload struct {
		Turn    int `json:"turn"`
		Step    int `json:"step"`
		Message struct {
			Role    string `json:"role"`
			ID      string `json:"id"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Source struct {
				Kind string `json:"kind"`
			} `json:"source"`
		} `json:"message"`
	}
	if err := json.Unmarshal(contextEvent.Data, &payload); err != nil {
		t.Fatalf("decode context data: %v", err)
	}
	if payload.Turn != 2 || payload.Step != 1 {
		t.Fatalf("turn/step = %d/%d, want 2/1", payload.Turn, payload.Step)
	}
	if payload.Message.Role != "system" || payload.Message.ID == "" {
		t.Fatalf("message = %+v", payload.Message)
	}
	wantNote := "session transferred, cwd changed from /tmp/old to /tmp/new"
	if len(payload.Message.Content) != 1 || payload.Message.Content[0].Type != "text" || payload.Message.Content[0].Text != wantNote {
		t.Fatalf("content = %+v, want %q", payload.Message.Content, wantNote)
	}
	if payload.Message.Source.Kind != "session-transfer" {
		t.Fatalf("source.kind = %q", payload.Message.Source.Kind)
	}
}

func TestPlanImportLogSameCwdIsContextFreeAndRewritesCreationCwd(t *testing.T) {
	header := testHeader("session-src", "/tmp/same")
	original := testLog(t, "none", header,
		testEventLine(t, "turn/start", 0, map[string]any{"turn": 1}),
		testEventLine(t, "working-directory/change", 1, map[string]any{"cwd": "/tmp/same"}),
	)
	plan, err := planImportLog(original, "none", "/tmp/same", "session-new", "/tmp/same", 1)
	if err != nil {
		t.Fatalf("planImportLog: %v", err)
	}
	if plan.cwdChanged {
		t.Fatal("same cwd reported as changed")
	}
	if plan.lastSeq != 1 {
		t.Fatalf("lastSeq = %d, want 1 (no context event)", plan.lastSeq)
	}
	againPlan, err := planImportLog(original, "none", "/tmp/same", "session-new", "/tmp/same", 1)
	if err != nil {
		t.Fatalf("second planImportLog: %v", err)
	}
	if !bytes.Equal(plan.log, againPlan.log) {
		t.Fatal("same-cwd rewrite is not deterministic")
	}
	if !bytes.HasPrefix(plan.log, []byte("{")) {
		t.Fatal("plain jsonl was not kept plain")
	}
	inspect, err := inspectLog(plan.log, "none")
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if inspect.id != "session-new" || inspect.header.Cwd != "/tmp/same" {
		t.Fatalf("inspect = %+v", inspect)
	}
	plain, err := sessionformat.DecodeLog(plan.log, "none")
	if err != nil {
		t.Fatalf("sessionformat.DecodeLog: %v", err)
	}
	if got := len(splitLogLines(plain)); got != 3 {
		t.Fatalf("lines = %d, want 3 (header + 2 events)", got)
	}

	// A session that never moved: the header cwd is the source cwd and follows.
	moved := testLog(t, "zstd", testHeader("session-src", "/tmp/same"),
		testEventLine(t, "turn/start", 0, map[string]any{"turn": 1}))
	plan2, err := planImportLog(moved, "zstd", "/tmp/same", "session-new", "/tmp/elsewhere", 1)
	if err != nil {
		t.Fatalf("planImportLog move: %v", err)
	}
	if !plan2.cwdChanged {
		t.Fatal("changed cwd reported as unchanged")
	}
	inspect2, err := inspectLog(plan2.log, "zstd")
	if err != nil {
		t.Fatalf("inspect move: %v", err)
	}
	if inspect2.header.Cwd != "/tmp/elsewhere" {
		t.Fatalf("header cwd = %q, want the new cwd", inspect2.header.Cwd)
	}
}

func TestPlanImportLogRejectsBadInput(t *testing.T) {
	header := testHeader("session-src", "/tmp/proj")
	original := testLog(t, "none", header, testEventLine(t, "turn/start", 0, map[string]any{"turn": 1}))
	if _, err := planImportLog(original, "none", "/tmp/proj", "", "/tmp/new", 1); err == nil {
		t.Fatal("empty new id accepted")
	}
	if _, err := planImportLog(original, "none", "/tmp/proj", "session-new", "relative/cwd", 1); err == nil {
		t.Fatal("relative new cwd accepted")
	}
	if _, err := planImportLog([]byte("not a log"), "none", "/tmp/proj", "session-new", "/tmp/new", 1); err == nil {
		t.Fatal("non-log bytes accepted")
	}
}

func TestAttachmentsContentAddressedStore(t *testing.T) {
	home := t.TempDir()
	data := []byte("attachment bytes")
	id, wrote, err := SaveAttachment(home, data)
	if err != nil || !wrote {
		t.Fatalf("SaveAttachment: wrote=%v err=%v", wrote, err)
	}
	if !strings.HasPrefix(id, "sha256:") || len(id) != 7+64 {
		t.Fatalf("id = %q", id)
	}
	// The same bytes again reuse the object.
	if id2, wrote2, err := SaveAttachment(home, data); err != nil || wrote2 || id2 != id {
		t.Fatalf("second SaveAttachment: %q wrote=%v err=%v", id2, wrote2, err)
	}
	loaded, err := LoadAttachment(home, id)
	if err != nil || !bytes.Equal(loaded, data) {
		t.Fatalf("LoadAttachment: %q err=%v", loaded, err)
	}
	digest := strings.TrimPrefix(id, "sha256:")
	if got := ObjectPath(home, digest); got != filepath.Join(home, "attachments", "v1", "objects", digest[:2], digest) {
		t.Fatalf("ObjectPath = %q", got)
	}
	if _, err := os.Stat(ObjectPath(home, digest)); err != nil {
		t.Fatalf("stored object path: %v", err)
	}
	if _, err := LoadAttachment(home, "sha256:short"); err == nil {
		t.Fatal("malformed attachment id accepted")
	}
	if _, err := LoadAttachment("", id); err == nil {
		t.Fatal("empty home accepted")
	}
	if _, _, err := SaveAttachment("", data); err == nil {
		t.Fatal("empty home accepted on save")
	}
}
