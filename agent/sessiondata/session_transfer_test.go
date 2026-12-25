package sessiondata

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestSessionArchiveDescriptorAgreesWithItsBytes(t *testing.T) {
	data := []byte("complete-archive-bytes")
	archive := NewSessionArchive("session-a", "/tmp/work", data)
	if archive.SessionID != "session-a" || archive.Cwd != "/tmp/work" {
		t.Fatalf("archive identity = %+v", archive)
	}
	if archive.Size != int64(len(data)) {
		t.Fatalf("size = %d, want %d", archive.Size, len(data))
	}
	sum := sha256.Sum256(data)
	if archive.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha256 = %q", archive.SHA256)
	}
	if err := archive.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	wrongSize := archive
	wrongSize.Size++
	if err := wrongSize.Validate(); !errors.Is(err, ErrSessionArchiveInvalid) {
		t.Errorf("wrong size = %v, want ErrSessionArchiveInvalid", err)
	}
	wrongSum := archive
	wrongSum.SHA256 = "deadbeef"
	if err := wrongSum.Validate(); !errors.Is(err, ErrSessionArchiveInvalid) {
		t.Errorf("wrong sha256 = %v, want ErrSessionArchiveInvalid", err)
	}
	if err := (SessionArchive{}).Validate(); !errors.Is(err, ErrSessionArchiveInvalid) {
		t.Errorf("empty archive = %v, want ErrSessionArchiveInvalid", err)
	}
}

func TestSessionArchiveBytesAreNotSerialized(t *testing.T) {
	archive := NewSessionArchive("session-a", "/tmp/work", []byte("complete-archive-bytes"))
	raw, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "complete-archive-bytes") {
		t.Fatalf("archive bytes leaked into JSON: %s", text)
	}
	for _, field := range []string{`"size"`, `"sha256"`, `"session_id"`} {
		if !strings.Contains(text, field) {
			t.Errorf("JSON lacks %s: %s", field, text)
		}
	}
}

func TestSessionTransferProgressNeutralShape(t *testing.T) {
	progress := SessionTransferProgress{
		OperationID:  "op-1",
		SourceID:     "dsh-go",
		Kind:         SessionTransferImport,
		State:        SessionTransferFailed,
		Phase:        SessionTransferTransferring,
		SessionID:    "session-a",
		BytesDone:    10,
		BytesTotal:   20,
		Attempts:     2,
		FailureClass: FailureUnavailable,
		Message:      "daemon not answering",
		UpdatedAt:    1700000000000,
	}
	raw, err := json.Marshal(progress)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"operation_id"`, `"kind":"import"`, `"state":"failed"`, `"failure_class":"unavailable"`, `"bytes_total":20`} {
		if !strings.Contains(string(raw), field) {
			t.Errorf("progress JSON lacks %s: %s", field, raw)
		}
	}
}
