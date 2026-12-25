package sessiontransfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/sessionformat"
	"github.com/xhd2015/agent-pro/agent/dsh/sessionlayout"
)

// Store is one DSH home's session storage, as the transfer core needs it.
//
// A runner adapter implements it over its own store: leases, locking, atomic
// publishing and directory removal stay the store's business. The methods
// return this package's sentinels (ErrNotFound, ErrSessionActive,
// ErrSessionExists, ErrCwdMissing, ErrCwdInvalid) when that is what happened.
type Store interface {
	// ReadArtifact returns one session's complete artifact bytes and encoding
	// ("zstd" or "none"), under whatever liveness/lease rule the store enforces.
	ReadArtifact(ctx context.Context, sessionID string) (log []byte, encoding string, err error)
	// PublishSession writes a new session's complete log bytes as spec.ID in
	// spec.Cwd. The log already carries the rewritten header id and cwd and any
	// context event. An existing id is ErrSessionExists; the directory is
	// published atomically, never half-written.
	PublishSession(ctx context.Context, spec PublishSpec) error
	// DeleteSession removes one session's directory; deleted is false when the
	// session was already absent.
	DeleteSession(ctx context.Context, sessionID string) (deleted bool, err error)
}

// PublishSpec is one session to publish from complete log bytes.
type PublishSpec struct {
	ID       string
	Cwd      string
	Encoding string
	Log      []byte
}

// ExportRequest is one session to write as one archive file.
type ExportRequest struct {
	SessionID string `json:"sessionId"`
	Path      string `json:"path"`
}

// ExportSummary describes the archive that was written: its path, format, size
// and sha256, how many attachments are inside and which referenced ones were
// missing from this home.
type ExportSummary struct {
	SessionID          string   `json:"sessionId"`
	Path               string   `json:"path"`
	Format             string   `json:"format"`
	Compression        string   `json:"compression"`
	Size               int64    `json:"size"`
	SHA256             string   `json:"sha256"`
	Attachments        int      `json:"attachments"`
	MissingAttachments []string `json:"missingAttachments"`
}

// Export writes one complete archive of the session to req.Path.
//
// It rewrites an existing file atomically (temp file in the same directory, then
// rename) and accepts any absolute path whose parent directory exists. Whether
// the session may be exported right now (a turn running, another process
// holding its lease) is Store.ReadArtifact's refusal.
func Export(ctx context.Context, store Store, home string, req ExportRequest) (ExportSummary, error) {
	id := strings.TrimSpace(req.SessionID)
	if id == "" {
		return ExportSummary{}, fmt.Errorf("%w: sessionId is required", ErrInvalidRequest)
	}
	path, err := cleanExportPath(req.Path)
	if err != nil {
		return ExportSummary{}, err
	}
	logBytes, encoding, err := store.ReadArtifact(ctx, id)
	if err != nil {
		return ExportSummary{}, err
	}
	inspect, err := inspectLog(logBytes, encoding)
	if err != nil {
		return ExportSummary{}, err
	}
	headerLine, err := sessionformat.EncodeHeader(inspect.header)
	if err != nil {
		return ExportSummary{}, fmt.Errorf("sessiontransfer: encode header: %w", err)
	}
	manifest := Manifest{
		Format:          FormatV1,
		Compression:     CompressionGzip,
		Encoding:        encoding,
		SourceSessionID: inspect.id,
		SourceCwd:       inspect.cwd,
		LastSeq:         inspect.lastSeq,
		Header:          headerLine,
		Attachments:     []Attachment{},
	}
	var objects []AttachmentObject
	for _, attachmentID := range inspect.attachmentIDs {
		data, loadErr := LoadAttachment(home, attachmentID)
		if loadErr == nil {
			sum := sha256.Sum256(data)
			if "sha256:"+hex.EncodeToString(sum[:]) != attachmentID {
				loadErr = fmt.Errorf("object content does not match its id")
			}
		}
		if loadErr != nil {
			manifest.MissingAttachments = append(manifest.MissingAttachments, attachmentID)
			continue
		}
		manifest.Attachments = append(manifest.Attachments, Attachment{ID: attachmentID, Size: int64(len(data))})
		objects = append(objects, AttachmentObject{ID: attachmentID, Data: data})
	}
	sort.Strings(manifest.MissingAttachments)

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".dsh-export-*")
	if err != nil {
		return ExportSummary{}, fmt.Errorf("%w: %v", ErrPathInvalid, err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	size, digest, err := EncodeArchive(tmp, manifest, logBytes, objects)
	if err != nil {
		cleanup()
		return ExportSummary{}, err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return ExportSummary{}, fmt.Errorf("sessiontransfer: sync archive: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return ExportSummary{}, fmt.Errorf("sessiontransfer: close archive: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return ExportSummary{}, fmt.Errorf("%w: publish archive: %v", ErrPathInvalid, err)
	}
	missing := manifest.MissingAttachments
	if missing == nil {
		missing = []string{}
	}
	return ExportSummary{
		SessionID:          inspect.id,
		Path:               path,
		Format:             FormatV1,
		Compression:        CompressionGzip,
		Size:               size,
		SHA256:             digest,
		Attachments:        len(objects),
		MissingAttachments: missing,
	}, nil
}

// cleanExportPath validates an export target: absolute, a parent directory that
// exists, and not itself a directory.
func cleanExportPath(raw string) (string, error) {
	path := strings.TrimSpace(raw)
	if path == "" || !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: export path must be absolute", ErrPathInvalid)
	}
	dir := filepath.Dir(path)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: export directory does not exist: %s", ErrPathInvalid, dir)
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return "", fmt.Errorf("%w: export path is a directory: %s", ErrPathInvalid, path)
	}
	return path, nil
}

// ImportRequest is one complete archive file to materialize as a session.
type ImportRequest struct {
	// Path is the archive file on this machine.
	Path string `json:"path"`
	// Cwd is the working directory the imported session runs in; absolute.
	Cwd string `json:"cwd"`
	// CreateCwd asks for Cwd to be created (MkdirAll) when it does not exist.
	CreateCwd bool `json:"createCwd,omitempty"`
	// SessionID pins the new session id (an idempotent-retry hook for the
	// caller). Empty lets the core mint one.
	SessionID string `json:"sessionId,omitempty"`
}

// ImportResult reports the session that was created.
type ImportResult struct {
	SessionID          string `json:"sessionId"`
	Cwd                string `json:"cwd"`
	CwdChanged         bool   `json:"cwdChanged"`
	ContextInjected    bool   `json:"contextInjected"`
	AttachmentsWritten int    `json:"attachmentsWritten"`
	AttachmentsReused  int    `json:"attachmentsReused"`
	LastSeq            int64  `json:"lastSeq"`
}

// Import creates one session from one complete archive file.
//
// The archive is validated in full before anything is written. Attachments are
// placed into this home's content-addressed store first (storing them is
// harmless if the session creation then fails: a retry reuses them). The Store
// publishes the session directory by one rename, so an interrupted import is
// invisible.
//
// When Cwd differs from the archive's source cwd, the log's cwd fields are
// rewritten and a system/message context event states the move:
//
//	session transferred, cwd changed from <source> to <target>
func Import(ctx context.Context, store Store, home string, req ImportRequest) (ImportResult, error) {
	path := strings.TrimSpace(req.Path)
	if path == "" || !filepath.IsAbs(path) {
		return ImportResult{}, fmt.Errorf("%w: archive path must be absolute", ErrPathInvalid)
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ImportResult{}, fmt.Errorf("%w: archive %q is not a readable file", ErrPathInvalid, path)
	}
	cwd := strings.TrimSpace(req.Cwd)
	if cwd == "" || !filepath.IsAbs(cwd) {
		return ImportResult{}, fmt.Errorf("%w: %q", ErrCwdInvalid, req.Cwd)
	}
	cwd = filepath.Clean(cwd)
	if cwdInfo, statErr := os.Stat(cwd); statErr != nil {
		if !os.IsNotExist(statErr) {
			return ImportResult{}, fmt.Errorf("sessiontransfer: inspect cwd: %w", statErr)
		}
		if !req.CreateCwd {
			return ImportResult{}, fmt.Errorf("%w: %s", ErrCwdMissing, cwd)
		}
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			return ImportResult{}, fmt.Errorf("sessiontransfer: create cwd: %w", err)
		}
	} else if !cwdInfo.IsDir() {
		return ImportResult{}, fmt.Errorf("%w: %s is not a directory", ErrCwdInvalid, cwd)
	}

	file, err := os.Open(path)
	if err != nil {
		return ImportResult{}, fmt.Errorf("%w: %v", ErrPathInvalid, err)
	}
	archive, err := DecodeArchive(file)
	_ = file.Close()
	if err != nil {
		return ImportResult{}, err
	}
	header, err := archive.Manifest.HeaderValue()
	if err != nil {
		return ImportResult{}, err
	}
	encoding := archive.Manifest.Encoding
	sourceCwd := archive.Manifest.SourceCwd
	if sourceCwd == "" {
		sourceCwd = header.Cwd
	}
	newID := ""
	if pinned := strings.TrimSpace(req.SessionID); pinned != "" {
		newID = sessionlayout.NormalizeSessionID(pinned)
		if newID == "" {
			return ImportResult{}, fmt.Errorf("%w: sessionId is not a valid session id", ErrInvalidRequest)
		}
	}
	if newID == "" {
		newID = sessionlayout.NormalizeSessionID(sessionlayout.NewID())
	}
	plan, err := planImportLog(archive.Log, encoding, sourceCwd, newID, cwd, time.Now().UnixMilli())
	if err != nil {
		return ImportResult{}, err
	}

	written, reused := 0, 0
	for _, attachment := range archive.Attachments {
		id, wrote, storeErr := SaveAttachment(home, attachment.Data)
		if storeErr != nil {
			return ImportResult{}, fmt.Errorf("sessiontransfer: store attachment %s: %w", attachment.ID, storeErr)
		}
		if id != attachment.ID {
			return ImportResult{}, fmt.Errorf("%w: attachment %s hashes to %s", ErrArchiveInvalid, attachment.ID, id)
		}
		if wrote {
			written++
		} else {
			reused++
		}
	}
	if err := store.PublishSession(ctx, PublishSpec{
		ID:       newID,
		Cwd:      cwd,
		Encoding: encoding,
		Log:      plan.log,
	}); err != nil {
		return ImportResult{}, err
	}
	return ImportResult{
		SessionID:          newID,
		Cwd:                cwd,
		CwdChanged:         plan.cwdChanged,
		ContextInjected:    plan.cwdChanged,
		AttachmentsWritten: written,
		AttachmentsReused:  reused,
		LastSeq:            plan.lastSeq,
	}, nil
}

// DefaultImportCwd returns the source cwd an archive records, so a command line
// can default its --cwd to the directory the session came from. ok is false when
// the archive records no cwd.
func DefaultImportCwd(archivePath string) (cwd string, ok bool, err error) {
	manifest, err := ReadManifest(strings.TrimSpace(archivePath))
	if err != nil {
		return "", false, err
	}
	cwd = strings.TrimSpace(manifest.SourceCwd)
	if cwd == "" {
		return "", false, nil
	}
	return cwd, true, nil
}

// DeleteRequest names one session to remove.
type DeleteRequest struct {
	SessionID string `json:"sessionId"`
}

// DeleteResult reports whether the session was there to remove. A session that
// is already absent is a successful delete (AlreadyAbsent), so a retry after a
// lost answer is safe.
type DeleteResult struct {
	SessionID     string `json:"sessionId"`
	Deleted       bool   `json:"deleted"`
	AlreadyAbsent bool   `json:"alreadyAbsent"`
}

// Delete removes one session's directory. The content-addressed attachments are
// shared and stay; a caller's own sidecar records keyed by the session id are
// the caller's to prune.
func Delete(ctx context.Context, store Store, req DeleteRequest) (DeleteResult, error) {
	id := strings.TrimSpace(req.SessionID)
	if id == "" {
		return DeleteResult{}, fmt.Errorf("%w: sessionId is required", ErrInvalidRequest)
	}
	normalized := sessionlayout.NormalizeSessionID(id)
	deleted, err := store.DeleteSession(ctx, normalized)
	if err != nil {
		return DeleteResult{}, err
	}
	return DeleteResult{SessionID: normalized, Deleted: deleted, AlreadyAbsent: !deleted}, nil
}
