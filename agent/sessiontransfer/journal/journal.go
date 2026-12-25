// Package journal is the durable progress record of the file-level session
// transfer operations.
//
// One entry is keyed by (source id, operation id): the caller's operation id is
// the idempotency key, so a retry reads what an earlier attempt recorded, and a
// status read after a restart sees the same state. The record holds the neutral
// progress DTO plus the terminal result of the side-effecting operations
// (import, delete), which is what lets a repeated operation answer from the
// record instead of doing the side effect twice.
//
// A Store opened with an empty directory keeps its entries in memory only
// (tests, a process with no data dir of its own). A Store opened with a
// directory writes each entry as one JSON file, atomically (temporary file in
// the same directory, then rename), so a crash never leaves a half-written
// record.
package journal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/xhd2015/agent-pro/agent/dsh/sessionlayout"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Entry is one recorded operation: its progress and, for the side-effecting
// operations, the result a repeated operation answers from.
type Entry struct {
	Progress sessiondata.SessionTransferProgress `json:"progress"`
	// Import is the result of a succeeded import (nil until it succeeded).
	Import *sessiondata.SessionImportResult `json:"import,omitempty"`
	// Delete is the result of a succeeded delete (nil until it succeeded).
	Delete *sessiondata.SessionDeleteResult `json:"delete,omitempty"`
}

// Store keeps operation entries, in memory or on disk.
type Store struct {
	dir string

	mu      sync.Mutex
	entries map[string]Entry // memory mode only; keyed by sourceID + "\x00" + operationID
}

// Open returns a Store over dir. An empty dir keeps entries in memory only.
func Open(dir string) *Store {
	if dir == "" {
		return &Store{entries: map[string]Entry{}}
	}
	return &Store{dir: dir}
}

func memoryKey(sourceID, operationID string) string { return sourceID + "\x00" + operationID }

// Get reads the entry recorded for one (source id, operation id). found is
// false when the store holds none (or the entry belongs to another source).
func (s *Store) Get(sourceID, operationID string) (Entry, bool) {
	if s == nil || operationID == "" {
		return Entry{}, false
	}
	if s.dir == "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		entry, ok := s.entries[memoryKey(sourceID, operationID)]
		return entry, ok
	}
	raw, err := os.ReadFile(s.path(operationID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Entry{}, false
		}
		return Entry{}, false
	}
	var entry Entry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return Entry{}, false
	}
	if entry.Progress.SourceID != "" && sourceID != "" && entry.Progress.SourceID != sourceID {
		return Entry{}, false
	}
	return entry, true
}

// Put records one entry, replacing any earlier entry for the same operation.
func (s *Store) Put(sourceID, operationID string, entry Entry) error {
	if s == nil {
		return nil
	}
	if operationID == "" {
		return fmt.Errorf("sessiontransfer/journal: operation id is required")
	}
	if entry.Progress.SourceID == "" {
		entry.Progress.SourceID = sourceID
	}
	if s.dir == "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.entries[memoryKey(sourceID, operationID)] = entry
		return nil
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("sessiontransfer/journal: encode entry: %w", err)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("sessiontransfer/journal: create dir: %w", err)
	}
	tmp, err := os.CreateTemp(s.dir, ".entry-*.tmp")
	if err != nil {
		return fmt.Errorf("sessiontransfer/journal: temp file: %w", err)
	}
	name := tmp.Name()
	written := false
	defer func() {
		if !written {
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sessiontransfer/journal: write entry: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sessiontransfer/journal: chmod entry: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("sessiontransfer/journal: close entry: %w", err)
	}
	if err := os.Rename(name, s.path(operationID)); err != nil {
		return fmt.Errorf("sessiontransfer/journal: publish entry: %w", err)
	}
	written = true
	return nil
}

// path encodes the operation id as one injective filesystem-safe file name: an
// operation id is caller-supplied text, so it is never used as a raw path
// segment.
func (s *Store) path(operationID string) string {
	segment, err := sessionlayout.EncodeSegment(operationID)
	if err != nil {
		segment = "op"
	}
	return filepath.Join(s.dir, segment+".json")
}
