package sessiontransfer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The DSH attachment store is content-addressed: one object per sha256 under
// <home>/attachments/v1/objects/<hex[:2]>/<hex>. Node dsh and dsh-go keep the
// same layout, each in its own home.

// ObjectPath returns one attachment object's path in a DSH home's store. The
// digest is the 64 lowercase hex digits (no "sha256:" prefix).
func ObjectPath(home, digest string) string {
	return filepath.Join(home, "attachments", "v1", "objects", digest[:2], digest)
}

// parseAttachmentID validates one attachment id ("sha256:<64 hex>") and returns
// its hex digest.
func parseAttachmentID(attachmentID string) (string, error) {
	digest := strings.TrimPrefix(attachmentID, "sha256:")
	if len(digest) != 64 {
		return "", fmt.Errorf("sessiontransfer: invalid attachment id")
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return "", fmt.Errorf("sessiontransfer: invalid attachment id")
	}
	return digest, nil
}

// AttachmentPath returns one attachment's path in a DSH home's store from its
// "sha256:<hex>" id.
func AttachmentPath(home, attachmentID string) (string, error) {
	if strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("sessiontransfer: attachment home is required")
	}
	digest, err := parseAttachmentID(attachmentID)
	if err != nil {
		return "", err
	}
	return ObjectPath(home, digest), nil
}

// LoadAttachment reads one attachment ("sha256:<hex>") from a DSH home's
// content-addressed store.
func LoadAttachment(home, attachmentID string) ([]byte, error) {
	path, err := AttachmentPath(home, attachmentID)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// SaveAttachment writes data into a DSH home's content-addressed attachment
// store and returns its id ("sha256:<hex>"). wrote reports whether a new object
// was created; identical bytes already stored are reused.
func SaveAttachment(home string, data []byte) (id string, wrote bool, err error) {
	if strings.TrimSpace(home) == "" {
		return "", false, fmt.Errorf("sessiontransfer: attachment home is required")
	}
	digest := sha256.Sum256(data)
	encoded := hex.EncodeToString(digest[:])
	dir := filepath.Join(home, "attachments", "v1", "objects", encoded[:2])
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", false, err
	}
	path := filepath.Join(dir, encoded)
	// Content addressing makes a repeat write a no-op, which is the dedup the
	// store is for: the same screenshot sent twice is one object.
	if existing, readErr := os.ReadFile(path); readErr == nil && bytes.Equal(existing, data) {
		return "sha256:" + encoded, false, nil
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", false, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", false, err
	}
	if err := tmp.Close(); err != nil {
		return "", false, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return "", false, fmt.Errorf("sessiontransfer: store attachment: %w", err)
	}
	return "sha256:" + encoded, true, nil
}
