package adapter

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/sessionlayout"
	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessiontransfer"
	"github.com/xhd2015/agent-pro/agent/sessiontransfer/journal"
)

var (
	_ sessionadapter.SessionExporter               = (*Adapter)(nil)
	_ sessionadapter.SessionImporter               = (*Adapter)(nil)
	_ sessionadapter.SessionDeleter                = (*Adapter)(nil)
	_ sessionadapter.SessionTransferSupport        = (*Adapter)(nil)
	_ sessionadapter.SessionTransferProgressReader = (*Adapter)(nil)
)

const (
	// transferChunkBytes is the streaming copy unit: an archive is read from or
	// written to the staging file in chunks of this size, and each chunk advances
	// the recorded progress.
	transferChunkBytes = 1 << 20
	// transferTempPrefix names the per-operation staging directory, so an
	// interrupted operation's leftovers are recognisable.
	transferTempPrefix = "agent-pro-dsh-transfer-"
	// transferArchiveName is the complete .tar.gz staged inside that directory.
	transferArchiveName = "session.tar.gz"
)

// SupportedSessionTransfer reports whether this source's backend serves the
// file-level session transfer endpoints (session/export, session/import,
// session/delete). Only the source knows: dsh and dsh-go share this adapter and
// only dsh-go serves them, so the caller sets Source.SessionTransfer.
//
// A Node dsh source declares none of the three operations; the transfer
// methods refuse it with ErrUnsupportedRunner even if called directly.
func (a *Adapter) SupportedSessionTransfer() sessionadapter.SessionTransferCapabilities {
	return sessionadapter.SessionTransferCapabilities{
		Export: a.src.SessionTransfer,
		Import: a.src.SessionTransfer,
		Delete: a.src.SessionTransfer,
	}
}

// transferStore is this adapter's operation journal. A nil journal (a test that
// built an Adapter without the factory) is opened in memory.
func (a *Adapter) transferStore() *journal.Store {
	a.transferMu.Lock()
	defer a.transferMu.Unlock()
	if a.transfers == nil {
		a.transfers = journal.Open(a.opts.TransferDir)
	}
	return a.transfers
}

// transferEntry reads the recorded entry for one operation, or the zero entry
// when the operation id is empty (no recording) or nothing was recorded yet.
func (a *Adapter) transferEntry(store *journal.Store, operationID string) journal.Entry {
	if operationID == "" {
		return journal.Entry{}
	}
	if entry, ok := store.Get(a.src.ID, operationID); ok {
		return entry
	}
	return journal.Entry{}
}

// ExportSession exports one session's complete file-level archive.
//
// The archive is dsh-go's: the adapter asks it to write one complete .tar.gz to
// a staging path on this machine, then streams that file into the returned
// archive in chunks, verifying the size and sha256 dsh-go reported. The staging
// directory exists only for the duration of the call.
//
// OperationID (when non-empty) records progress and attempts in the journal; an
// export is read-only, so a retry simply runs again.
func (a *Adapter) ExportSession(ctx context.Context, req sessiondata.SessionExportRequest) (sessiondata.SessionArchive, error) {
	if !a.src.SessionTransfer {
		return sessiondata.SessionArchive{}, fmt.Errorf("%w: session export for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		return sessiondata.SessionArchive{}, fmt.Errorf("%w: session export needs a session id", sessiondata.ErrSessionTransferInvalidRequest)
	}
	operationID := strings.TrimSpace(req.OperationID)
	store := a.transferStore()
	entry := a.transferEntry(store, operationID)
	progress := entry.Progress
	progress.OperationID = operationID
	progress.SourceID = a.src.ID
	progress.Kind = sessiondata.SessionTransferExport
	progress.State = sessiondata.SessionTransferRunning
	progress.Phase = sessiondata.SessionTransferPreparing
	progress.SessionID = sessionID
	progress.Cwd = ""
	progress.BytesDone = 0
	progress.BytesTotal = 0
	progress.Attempts++
	progress.FailureClass = ""
	progress.Message = ""
	progress.UpdatedAt = time.Now().UnixMilli()
	save := func() {
		if operationID == "" {
			return
		}
		entry.Progress = progress
		_ = store.Put(a.src.ID, operationID, entry)
	}
	save()
	fail := func(err error) (sessiondata.SessionArchive, error) {
		progress.State = sessiondata.SessionTransferFailed
		progress.Phase = sessiondata.SessionTransferSettled
		progress.FailureClass = transferFailureClass(err)
		progress.Message = strings.TrimSpace(err.Error())
		progress.UpdatedAt = time.Now().UnixMilli()
		save()
		return sessiondata.SessionArchive{}, err
	}

	client, err := a.webClient()
	if err != nil {
		return fail(err)
	}
	tmpDir, err := os.MkdirTemp("", transferTempPrefix)
	if err != nil {
		return fail(fmt.Errorf("session transfer: staging dir: %w", err))
	}
	defer os.RemoveAll(tmpDir)
	archivePath := filepath.Join(tmpDir, transferArchiveName)

	summary, err := client.ExportSession(ctx, sessionID, archivePath)
	if err != nil {
		return fail(dshTransferError(err, a.src.ID))
	}
	progress.Phase = sessiondata.SessionTransferTransferring
	progress.BytesTotal = summary.Size
	save()

	data, sum, err := readTransferFile(archivePath, func(done int64) {
		progress.BytesDone = done
		save()
	})
	if err != nil {
		return fail(err)
	}
	if summary.Size > 0 && int64(len(data)) != summary.Size {
		return fail(fmt.Errorf("%w: exported archive is %d bytes, summary says %d", sessiondata.ErrSessionArchiveInvalid, len(data), summary.Size))
	}
	if summary.SHA256 == "" || !strings.EqualFold(sum, summary.SHA256) {
		return fail(fmt.Errorf("%w: exported archive sha256 %s does not match summary %s", sessiondata.ErrSessionArchiveInvalid, sum, summary.SHA256))
	}
	manifest, err := sessiontransfer.ReadManifest(archivePath)
	if err != nil {
		return fail(fmt.Errorf("%w: exported archive manifest: %v", sessiondata.ErrSessionArchiveInvalid, err))
	}
	archived := summary.SessionID
	if strings.TrimSpace(archived) == "" {
		archived = sessionID
	}
	result := sessiondata.NewSessionArchive(archived, manifest.SourceCwd, data)

	progress.State = sessiondata.SessionTransferSucceeded
	progress.Phase = sessiondata.SessionTransferSettled
	progress.SessionID = result.SessionID
	progress.Cwd = result.Cwd
	progress.BytesDone = int64(len(data))
	progress.BytesTotal = int64(len(data))
	progress.UpdatedAt = time.Now().UnixMilli()
	save()
	return result, nil
}

// ImportSession materializes one session from a complete file-level archive.
//
// The archive bytes are staged to a temporary file in chunks (advancing the
// recorded progress), verified against the archive's sha256, and handed to
// dsh-go's session/import. A non-empty OperationID makes a repeated call
// idempotent: the new session id is pinned before the first attempt and kept in
// the journal, a succeeded import answers from the journal without importing
// twice, and a failed attempt's retry reuses the same pinned id.
func (a *Adapter) ImportSession(ctx context.Context, req sessiondata.SessionImportRequest) (sessiondata.SessionImportResult, error) {
	if !a.src.SessionTransfer {
		return sessiondata.SessionImportResult{}, fmt.Errorf("%w: session import for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	if err := req.Archive.Validate(); err != nil {
		return sessiondata.SessionImportResult{}, err
	}
	cwd := strings.TrimSpace(req.Cwd)
	if cwd == "" {
		return sessiondata.SessionImportResult{}, fmt.Errorf("%w: no target directory", sessiondata.ErrSessionCwdInvalid)
	}
	operationID := strings.TrimSpace(req.OperationID)
	store := a.transferStore()
	entry := a.transferEntry(store, operationID)
	if operationID != "" && entry.Progress.State == sessiondata.SessionTransferSucceeded && entry.Import != nil {
		return *entry.Import, nil
	}

	progress := entry.Progress
	progress.OperationID = operationID
	progress.SourceID = a.src.ID
	progress.Kind = sessiondata.SessionTransferImport
	progress.State = sessiondata.SessionTransferRunning
	progress.Phase = sessiondata.SessionTransferPreparing
	pinned := strings.TrimSpace(req.SessionID)
	if pinned == "" {
		pinned = strings.TrimSpace(entry.Progress.SessionID)
	}
	if pinned == "" && operationID != "" {
		pinned = sessionlayout.NewSessionID()
	}
	progress.SessionID = pinned
	progress.Cwd = cwd
	progress.BytesDone = 0
	progress.BytesTotal = int64(len(req.Archive.Data))
	progress.Attempts++
	progress.FailureClass = ""
	progress.Message = ""
	progress.UpdatedAt = time.Now().UnixMilli()
	entry.Import = nil
	save := func() {
		if operationID == "" {
			return
		}
		entry.Progress = progress
		_ = store.Put(a.src.ID, operationID, entry)
	}
	save()
	fail := func(err error) (sessiondata.SessionImportResult, error) {
		progress.State = sessiondata.SessionTransferFailed
		progress.Phase = sessiondata.SessionTransferSettled
		progress.FailureClass = transferFailureClass(err)
		progress.Message = strings.TrimSpace(err.Error())
		progress.UpdatedAt = time.Now().UnixMilli()
		save()
		return sessiondata.SessionImportResult{}, err
	}

	tmpDir, err := os.MkdirTemp("", transferTempPrefix)
	if err != nil {
		return fail(fmt.Errorf("session transfer: staging dir: %w", err))
	}
	defer os.RemoveAll(tmpDir)
	archivePath := filepath.Join(tmpDir, transferArchiveName)

	progress.Phase = sessiondata.SessionTransferTransferring
	save()
	sum, err := writeTransferFile(archivePath, req.Archive.Data, func(done int64) {
		progress.BytesDone = done
		save()
	})
	if err != nil {
		return fail(err)
	}
	if !strings.EqualFold(sum, req.Archive.SHA256) {
		return fail(fmt.Errorf("%w: staged archive sha256 %s does not match %s", sessiondata.ErrSessionArchiveInvalid, sum, req.Archive.SHA256))
	}

	progress.Phase = sessiondata.SessionTransferCommitting
	save()
	client, err := a.webClient()
	if err != nil {
		return fail(err)
	}
	result, err := client.ImportSession(ctx, archivePath, cwd, pinned, req.CreateCwd)
	if err != nil {
		return fail(dshTransferError(err, a.src.ID))
	}
	imported := sessiondata.SessionImportResult{SessionID: strings.TrimSpace(result.SessionID), Cwd: strings.TrimSpace(result.Cwd)}
	if imported.SessionID == "" {
		imported.SessionID = pinned
	}
	if imported.Cwd == "" {
		imported.Cwd = cwd
	}
	progress.State = sessiondata.SessionTransferSucceeded
	progress.Phase = sessiondata.SessionTransferSettled
	progress.SessionID = imported.SessionID
	progress.Cwd = imported.Cwd
	progress.UpdatedAt = time.Now().UnixMilli()
	entry.Import = &imported
	save()
	return imported, nil
}

// DeleteSession deletes one session through dsh-go's session/delete.
//
// A non-empty OperationID answers a repeated delete from the journal's terminal
// result; without one the call still repeats safely (dsh-go reports an already
// absent session as Deleted false, not an error).
func (a *Adapter) DeleteSession(ctx context.Context, req sessiondata.SessionDeleteRequest) (sessiondata.SessionDeleteResult, error) {
	if !a.src.SessionTransfer {
		return sessiondata.SessionDeleteResult{}, fmt.Errorf("%w: session delete for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		return sessiondata.SessionDeleteResult{}, fmt.Errorf("%w: session delete needs a session id", sessiondata.ErrSessionTransferInvalidRequest)
	}
	operationID := strings.TrimSpace(req.OperationID)
	store := a.transferStore()
	entry := a.transferEntry(store, operationID)
	if operationID != "" && entry.Progress.State == sessiondata.SessionTransferSucceeded && entry.Delete != nil {
		return *entry.Delete, nil
	}

	progress := entry.Progress
	progress.OperationID = operationID
	progress.SourceID = a.src.ID
	progress.Kind = sessiondata.SessionTransferDelete
	progress.State = sessiondata.SessionTransferRunning
	progress.Phase = sessiondata.SessionTransferPreparing
	progress.SessionID = sessionID
	progress.Cwd = ""
	progress.Attempts++
	progress.FailureClass = ""
	progress.Message = ""
	progress.UpdatedAt = time.Now().UnixMilli()
	entry.Delete = nil
	save := func() {
		if operationID == "" {
			return
		}
		entry.Progress = progress
		_ = store.Put(a.src.ID, operationID, entry)
	}
	save()
	fail := func(err error) (sessiondata.SessionDeleteResult, error) {
		progress.State = sessiondata.SessionTransferFailed
		progress.Phase = sessiondata.SessionTransferSettled
		progress.FailureClass = transferFailureClass(err)
		progress.Message = strings.TrimSpace(err.Error())
		progress.UpdatedAt = time.Now().UnixMilli()
		save()
		return sessiondata.SessionDeleteResult{}, err
	}

	client, err := a.webClient()
	if err != nil {
		return fail(err)
	}
	progress.Phase = sessiondata.SessionTransferCommitting
	save()
	deleted, err := client.DeleteSession(ctx, sessionID)
	if err != nil {
		return fail(dshTransferError(err, a.src.ID))
	}
	result := sessiondata.SessionDeleteResult{SessionID: strings.TrimSpace(deleted.SessionID), Deleted: deleted.Deleted}
	if result.SessionID == "" {
		result.SessionID = sessionID
	}
	progress.State = sessiondata.SessionTransferSucceeded
	progress.Phase = sessiondata.SessionTransferSettled
	progress.SessionID = result.SessionID
	progress.UpdatedAt = time.Now().UnixMilli()
	entry.Delete = &result
	save()
	return result, nil
}

// SessionTransferProgress reads one operation's recorded progress from this
// adapter's journal. found is false when no record exists for the id.
func (a *Adapter) SessionTransferProgress(ctx context.Context, operationID string) (sessiondata.SessionTransferProgress, bool, error) {
	operationID = strings.TrimSpace(operationID)
	if operationID == "" {
		return sessiondata.SessionTransferProgress{}, false, fmt.Errorf("%w: progress needs an operation id", sessiondata.ErrSessionTransferInvalidRequest)
	}
	entry, ok := a.transferStore().Get(a.src.ID, operationID)
	if !ok {
		return sessiondata.SessionTransferProgress{}, false, nil
	}
	return entry.Progress, true, nil
}

// readTransferFile streams one staged archive into memory in chunks, hashing
// the bytes as it goes and reporting progress after each chunk.
func readTransferFile(path string, onChunk func(done int64)) ([]byte, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, "", fmt.Errorf("%w: exported archive: %v", sessiondata.ErrSessionTransferPathInvalid, err)
	}
	defer file.Close()
	hash := sha256.New()
	var out bytes.Buffer
	chunk := make([]byte, transferChunkBytes)
	var done int64
	for {
		n, readErr := file.Read(chunk)
		if n > 0 {
			out.Write(chunk[:n])
			hash.Write(chunk[:n])
			done += int64(n)
			if onChunk != nil {
				onChunk(done)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, "", fmt.Errorf("session transfer: read archive: %w", readErr)
		}
	}
	return out.Bytes(), hex.EncodeToString(hash.Sum(nil)), nil
}

// writeTransferFile stages one archive to a file in chunks, hashing the written
// bytes and reporting progress after each chunk.
func writeTransferFile(path string, data []byte, onChunk func(done int64)) (string, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("%w: stage archive: %v", sessiondata.ErrSessionTransferPathInvalid, err)
	}
	hash := sha256.New()
	var written int64
	for offset := 0; offset < len(data); {
		end := offset + transferChunkBytes
		if end > len(data) {
			end = len(data)
		}
		n, writeErr := file.Write(data[offset:end])
		if n > 0 {
			hash.Write(data[offset : offset+n])
			written += int64(n)
			if onChunk != nil {
				onChunk(written)
			}
		}
		if writeErr != nil {
			_ = file.Close()
			return "", fmt.Errorf("session transfer: stage archive: %w", writeErr)
		}
		offset += n
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("session transfer: close staged archive: %w", err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// dshTransferError maps dsh-go's transfer refusals onto the neutral errors the
// sessiondata DTOs declare. A refusal this adapter does not know is returned
// as it came.
func dshTransferError(err error, sourceID string) error {
	var rpcErr *dshweb.RPCError
	if !errors.As(err, &rpcErr) {
		return err
	}
	wrap := func(sentinel error) error {
		if message := strings.TrimSpace(rpcErr.Message); message != "" {
			return fmt.Errorf("%w: %s: %s", sentinel, sourceID, message)
		}
		return fmt.Errorf("%w: %s", sentinel, sourceID)
	}
	switch rpcErr.Code {
	case "session/not-found":
		return wrap(sessiondata.ErrActionSessionMissing)
	case "workspace/session-active":
		return wrap(sessiondata.ErrSessionActive)
	case "session/already-exists":
		return wrap(sessiondata.ErrSessionExists)
	case "session/import-archive-invalid":
		return wrap(sessiondata.ErrSessionArchiveInvalid)
	case "session/cwd-missing":
		return wrap(sessiondata.ErrSessionCwdMissing)
	case "session/cwd-invalid":
		return wrap(sessiondata.ErrSessionCwdInvalid)
	case "session/path-invalid":
		return wrap(sessiondata.ErrSessionTransferPathInvalid)
	case "gateway/bad-request":
		return wrap(sessiondata.ErrSessionTransferInvalidRequest)
	case "gateway/unimplemented":
		return fmt.Errorf("%w: session transfer for %s", sessionadapter.ErrUnsupportedRunner, sourceID)
	default:
		return err
	}
}

// transferFailureClass buckets a transfer error into the neutral failure
// classes the recorded progress reports.
func transferFailureClass(err error) sessiondata.FailureClass {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, sessiondata.ErrActionSessionMissing):
		return sessiondata.FailureNotFound
	case errors.Is(err, sessiondata.ErrSessionActive), errors.Is(err, sessiondata.ErrSessionExists):
		return sessiondata.FailureConflict
	case errors.Is(err, sessiondata.ErrSessionArchiveInvalid),
		errors.Is(err, sessiondata.ErrSessionCwdMissing),
		errors.Is(err, sessiondata.ErrSessionCwdInvalid),
		errors.Is(err, sessiondata.ErrSessionTransferInvalidRequest),
		errors.Is(err, sessiondata.ErrSessionTransferPathInvalid):
		return sessiondata.FailureInvalidRequest
	case errors.Is(err, sessionadapter.ErrUnsupportedRunner):
		return sessiondata.FailureUnsupported
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return sessiondata.FailureUnavailable
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return sessiondata.FailureUnavailable
	}
	return sessiondata.FailureInternal
}
