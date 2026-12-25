package sessiontransfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/xhd2015/agent-pro/agent/dsh/sessionformat"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type memArtifact struct {
	log      []byte
	encoding string
}

// memStore is the smallest Store: artifacts in memory, one id each.
type memStore struct {
	sessions map[string]memArtifact
}

func newMemStore() *memStore { return &memStore{sessions: map[string]memArtifact{}} }

func (m *memStore) ReadArtifact(_ context.Context, sessionID string) ([]byte, string, error) {
	artifact, ok := m.sessions[sessionID]
	if !ok {
		return nil, "", ErrNotFound
	}
	return append([]byte(nil), artifact.log...), artifact.encoding, nil
}

func (m *memStore) PublishSession(_ context.Context, spec PublishSpec) error {
	if _, ok := m.sessions[spec.ID]; ok {
		return ErrSessionExists
	}
	m.sessions[spec.ID] = memArtifact{log: append([]byte(nil), spec.Log...), encoding: spec.Encoding}
	return nil
}

func (m *memStore) DeleteSession(_ context.Context, sessionID string) (bool, error) {
	if _, ok := m.sessions[sessionID]; !ok {
		return false, nil
	}
	delete(m.sessions, sessionID)
	return true, nil
}

// seedMemSession seeds one session whose tool result references one stored
// attachment and one attachment that is not in any home.
func seedMemSession(t *testing.T, store *memStore, home, sourceCwd string) (sessionID, attachmentID, missingID string) {
	t.Helper()
	image := []byte("attachment bytes for the transfer test")
	var err error
	attachmentID, _, err = SaveAttachment(home, image)
	if err != nil {
		t.Fatalf("SaveAttachment: %v", err)
	}
	missingID = "sha256:" + strings.Repeat("cd", 32)
	sessionID = "session-src"
	logBytes := testLog(t, "zstd", testHeader(sessionID, sourceCwd),
		testEventLine(t, "turn/start", 0, map[string]any{"turn": 1}),
		testEventLine(t, "user/message", 1, map[string]any{
			"turn": 1, "step": 1,
			"message": map[string]any{"role": "user", "id": "m1", "content": []any{map[string]any{"type": "text", "text": "hello"}}},
		}),
		testEventLine(t, "tool/result", 2, map[string]any{
			"turn": 1, "step": 1,
			"message": map[string]any{"role": "tool", "content": []any{
				map[string]any{"type": "image", "attachment": map[string]any{"attachmentId": attachmentID}},
				map[string]any{"type": "text", "text": "lost: " + missingID},
			}},
		}),
	)
	store.sessions[sessionID] = memArtifact{log: logBytes, encoding: "zstd"}
	return sessionID, attachmentID, missingID
}

// lastEvent decodes the newest event of a stored session's log.
func lastEvent(t *testing.T, logBytes []byte, encoding string) sessionformat.Event {
	t.Helper()
	plain, err := sessionformat.DecodeLog(logBytes, encoding)
	if err != nil {
		t.Fatalf("sessionformat.DecodeLog: %v", err)
	}
	lines := splitLogLines(plain)
	var event sessionformat.Event
	if err := json.Unmarshal(lines[len(lines)-1], &event); err != nil {
		t.Fatalf("decode last event: %v", err)
	}
	return event
}

func TestExportImportDeleteRoundTripOverStore(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	sourceCwd := t.TempDir()
	store := newMemStore()
	sessionID, attachmentID, missingID := seedMemSession(t, store, home, sourceCwd)

	archivePath := filepath.Join(t.TempDir(), "a.tar.gz")
	summary, err := Export(ctx, store, home, ExportRequest{SessionID: sessionID, Path: archivePath})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if summary.SessionID != sessionID || summary.Path != archivePath {
		t.Fatalf("summary = %+v", summary)
	}
	if summary.Format != FormatV1 || summary.Compression != CompressionGzip {
		t.Fatalf("format = %s/%s", summary.Format, summary.Compression)
	}
	if summary.Attachments != 1 || len(summary.MissingAttachments) != 1 || summary.MissingAttachments[0] != missingID {
		t.Fatalf("attachments = %d, missing = %v", summary.Attachments, summary.MissingAttachments)
	}
	raw, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	if int64(len(raw)) != summary.Size {
		t.Fatalf("size = %d, file = %d", summary.Size, len(raw))
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != summary.SHA256 {
		t.Fatalf("sha = %s, want %s", summary.SHA256, hex.EncodeToString(sum[:]))
	}
	// The same session exports to the same bytes.
	secondPath := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := os.WriteFile(secondPath, []byte("old content"), 0o600); err != nil {
		t.Fatalf("seed target: %v", err)
	}
	second, err := Export(ctx, store, home, ExportRequest{SessionID: sessionID, Path: secondPath})
	if err != nil {
		t.Fatalf("second Export: %v", err)
	}
	if second.SHA256 != summary.SHA256 || second.Size != summary.Size {
		t.Fatalf("second export differs: %+v vs %+v", second, summary)
	}

	// Import into a fresh home + store with a new (missing) cwd.
	target := newMemStore()
	newCwd := filepath.Join(t.TempDir(), "work")
	if _, err := Import(ctx, target, t.TempDir(), ImportRequest{Path: archivePath, Cwd: newCwd}); !errors.Is(err, ErrCwdMissing) {
		t.Fatalf("import missing cwd = %v, want ErrCwdMissing", err)
	}
	if _, err := os.Stat(newCwd); !os.IsNotExist(err) {
		t.Fatalf("refused import created the cwd: %v", err)
	}
	targetHome := t.TempDir()
	result, err := Import(ctx, target, targetHome, ImportRequest{Path: archivePath, Cwd: newCwd, CreateCwd: true})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !strings.HasPrefix(result.SessionID, "session-") || result.SessionID == sessionID {
		t.Fatalf("imported id = %q", result.SessionID)
	}
	if result.Cwd != newCwd || !result.CwdChanged || !result.ContextInjected {
		t.Fatalf("import result = %+v", result)
	}
	if result.AttachmentsWritten != 1 || result.AttachmentsReused != 0 {
		t.Fatalf("attachments written/reused = %d/%d", result.AttachmentsWritten, result.AttachmentsReused)
	}
	if result.LastSeq != 3 {
		t.Fatalf("lastSeq = %d, want 3 (two events + context)", result.LastSeq)
	}
	if info, err := os.Stat(newCwd); err != nil || !info.IsDir() {
		t.Fatalf("cwd was not created: %v", err)
	}
	stored, ok := target.sessions[result.SessionID]
	if !ok {
		t.Fatal("imported session is not in the store")
	}
	inspect, err := inspectLog(stored.log, stored.encoding)
	if err != nil {
		t.Fatalf("inspect imported: %v", err)
	}
	if inspect.id != result.SessionID || inspect.cwd != newCwd || inspect.lastSeq != 3 {
		t.Fatalf("inspect imported = %+v", inspect)
	}
	if inspect.header.Cwd != newCwd {
		t.Fatalf("imported header cwd = %q, want %q (the header cwd was the source cwd)", inspect.header.Cwd, newCwd)
	}
	event := lastEvent(t, stored.log, stored.encoding)
	if event.Type != "system/message" {
		t.Fatalf("last event = %q, want system/message", event.Type)
	}
	var note struct {
		Turn    int `json:"turn"`
		Message struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(event.Data, &note); err != nil {
		t.Fatalf("decode note: %v", err)
	}
	wantNote := "session transferred, cwd changed from " + sourceCwd + " to " + newCwd
	if note.Turn != 1 || len(note.Message.Content) != 1 || note.Message.Content[0].Text != wantNote {
		t.Fatalf("context note = %+v, want turn 1 %q", note, wantNote)
	}
	attachmentBytes, err := LoadAttachment(targetHome, attachmentID)
	if err != nil || !bytes.Equal(attachmentBytes, []byte("attachment bytes for the transfer test")) {
		t.Fatalf("imported attachment = %q, %v", attachmentBytes, err)
	}

	// Importing again reuses the stored attachment and mints a new id.
	secondResult, err := Import(ctx, target, targetHome, ImportRequest{Path: archivePath, Cwd: newCwd})
	if err != nil {
		t.Fatalf("second Import: %v", err)
	}
	if secondResult.SessionID == result.SessionID {
		t.Fatal("two imports without a pinned id produced the same id")
	}
	if secondResult.AttachmentsWritten != 0 || secondResult.AttachmentsReused != 1 {
		t.Fatalf("attachments written/reused = %d/%d, want 0/1", secondResult.AttachmentsWritten, secondResult.AttachmentsReused)
	}

	// Importing at the source cwd rewrites nothing and injects nothing.
	unchanged := newMemStore()
	sameResult, err := Import(ctx, unchanged, t.TempDir(), ImportRequest{Path: archivePath, Cwd: sourceCwd})
	if err != nil {
		t.Fatalf("same-cwd Import: %v", err)
	}
	if sameResult.CwdChanged || sameResult.ContextInjected {
		t.Fatalf("same cwd still rewrote or injected: %+v", sameResult)
	}
	if sameResult.LastSeq != 2 {
		t.Fatalf("lastSeq = %d, want 2 (no context event)", sameResult.LastSeq)
	}
	if event := lastEvent(t, unchanged.sessions[sameResult.SessionID].log, "zstd"); event.Type != "tool/result" {
		t.Fatalf("same-cwd import ended with %q, want the original last event", event.Type)
	}

	// A pinned id is normalized; a duplicate pinned import is refused.
	pinned, err := Import(ctx, unchanged, t.TempDir(), ImportRequest{Path: archivePath, Cwd: sourceCwd, SessionID: "pinned-transfer"})
	if err != nil {
		t.Fatalf("pinned Import: %v", err)
	}
	if pinned.SessionID != "session-pinned-transfer" {
		t.Fatalf("pinned id = %q", pinned.SessionID)
	}
	if _, err := Import(ctx, unchanged, t.TempDir(), ImportRequest{Path: archivePath, Cwd: sourceCwd, SessionID: "pinned-transfer"}); !errors.Is(err, ErrSessionExists) {
		t.Fatalf("duplicate pinned import = %v, want ErrSessionExists", err)
	}

	// DefaultImportCwd reads the source cwd from the archive.
	if cwd, ok, err := DefaultImportCwd(archivePath); err != nil || !ok || cwd != sourceCwd {
		t.Fatalf("DefaultImportCwd = %q, %v, %v", cwd, ok, err)
	}

	// Delete: present, then absent; a bare id is normalized.
	deleted, err := Delete(ctx, store, DeleteRequest{SessionID: sessionID})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if !deleted.Deleted || deleted.AlreadyAbsent || deleted.SessionID != sessionID {
		t.Fatalf("delete result = %+v", deleted)
	}
	if _, ok := store.sessions[sessionID]; ok {
		t.Fatal("delete left the session in the store")
	}
	again, err := Delete(ctx, store, DeleteRequest{SessionID: sessionID})
	if err != nil {
		t.Fatalf("second Delete: %v", err)
	}
	if again.Deleted || !again.AlreadyAbsent {
		t.Fatalf("second delete result = %+v", again)
	}
	bare, err := Delete(ctx, store, DeleteRequest{SessionID: "some-bare-id"})
	if err != nil || bare.SessionID != "session-some-bare-id" || !bare.AlreadyAbsent {
		t.Fatalf("bare id delete = %+v, %v", bare, err)
	}
}

func TestExportAndImportRefusals(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	sourceCwd := t.TempDir()
	store := newMemStore()
	sessionID, _, _ := seedMemSession(t, store, home, sourceCwd)
	archivePath := filepath.Join(t.TempDir(), "a.tar.gz")
	if _, err := Export(ctx, store, home, ExportRequest{SessionID: sessionID, Path: archivePath}); err != nil {
		t.Fatalf("Export: %v", err)
	}

	if _, err := Export(ctx, store, home, ExportRequest{SessionID: "session-absent", Path: filepath.Join(t.TempDir(), "x.tar.gz")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("export absent = %v, want ErrNotFound", err)
	}
	if _, err := Export(ctx, store, home, ExportRequest{SessionID: sessionID, Path: "relative.tar.gz"}); !errors.Is(err, ErrPathInvalid) {
		t.Fatalf("export relative path = %v, want ErrPathInvalid", err)
	}
	if _, err := Export(ctx, store, home, ExportRequest{SessionID: sessionID, Path: filepath.Join(t.TempDir(), "no-such-dir", "x.tar.gz")}); !errors.Is(err, ErrPathInvalid) {
		t.Fatalf("export missing parent = %v, want ErrPathInvalid", err)
	}
	if _, err := Export(ctx, store, home, ExportRequest{SessionID: sessionID, Path: t.TempDir()}); !errors.Is(err, ErrPathInvalid) {
		t.Fatalf("export to a directory = %v, want ErrPathInvalid", err)
	}
	if _, err := Export(ctx, store, home, ExportRequest{Path: filepath.Join(t.TempDir(), "x.tar.gz")}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("export without an id = %v, want ErrInvalidRequest", err)
	}

	target := newMemStore()
	if _, err := Import(ctx, target, t.TempDir(), ImportRequest{Path: "relative.tar.gz", Cwd: t.TempDir()}); !errors.Is(err, ErrPathInvalid) {
		t.Fatalf("import relative archive = %v, want ErrPathInvalid", err)
	}
	if _, err := Import(ctx, target, t.TempDir(), ImportRequest{Path: filepath.Join(t.TempDir(), "absent.tar.gz"), Cwd: t.TempDir()}); !errors.Is(err, ErrPathInvalid) {
		t.Fatalf("import absent archive = %v, want ErrPathInvalid", err)
	}
	if _, err := Import(ctx, target, t.TempDir(), ImportRequest{Path: archivePath, Cwd: "relative/cwd"}); !errors.Is(err, ErrCwdInvalid) {
		t.Fatalf("import relative cwd = %v, want ErrCwdInvalid", err)
	}
	if _, err := Import(ctx, target, t.TempDir(), ImportRequest{Path: archivePath, Cwd: filepath.Join(t.TempDir(), "no-such-dir")}); !errors.Is(err, ErrCwdMissing) {
		t.Fatalf("import missing cwd = %v, want ErrCwdMissing", err)
	}
	garbage := filepath.Join(t.TempDir(), "garbage.tar.gz")
	if err := os.WriteFile(garbage, []byte("not an archive"), 0o600); err != nil {
		t.Fatalf("write garbage: %v", err)
	}
	if _, err := Import(ctx, target, t.TempDir(), ImportRequest{Path: garbage, Cwd: t.TempDir()}); !errors.Is(err, ErrArchiveInvalid) {
		t.Fatalf("import garbage = %v, want ErrArchiveInvalid", err)
	}
	if len(target.sessions) != 0 {
		t.Fatalf("refused imports created sessions: %v", target.sessions)
	}
	if _, _, err := DefaultImportCwd(garbage); !errors.Is(err, ErrArchiveInvalid) {
		t.Fatalf("DefaultImportCwd garbage = %v, want ErrArchiveInvalid", err)
	}
	if _, err := Delete(ctx, target, DeleteRequest{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("delete without an id = %v, want ErrInvalidRequest", err)
	}
}
