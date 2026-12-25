package sessiondata

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Session transfer: the neutral contract for moving one session's complete
// file-level archive out of, into, or out of a runner's store.
//
// dsh-go's unit of transfer is one complete `.tar.gz` file
// (`dsh-session-archive/v1`): export writes one archive, import materializes
// one, and delete removes a session. Chunked streaming, progress records and
// operation-id idempotency live in the adapter layer; the DTOs here name only
// the archive and its facts, so a consumer never imports the runner that serves
// it.

// Neutral refusals a session transfer can answer with. A runner maps its own
// refusal onto one of these (wrapped). A missing session answers the existing
// ErrActionSessionMissing and a busy one ErrSessionActive.
var (
	// ErrSessionArchiveInvalid means the archive bytes or their descriptor do
	// not validate: not a complete `dsh-session-archive/v1` container, or its
	// size / sha256 disagree with the bytes.
	ErrSessionArchiveInvalid = errors.New("the session archive is invalid")
	// ErrSessionCwdMissing means the import target directory does not exist and
	// the request did not ask to create it.
	ErrSessionCwdMissing = errors.New("the target directory does not exist")
	// ErrSessionCwdInvalid means the import target is not an absolute, usable
	// directory.
	ErrSessionCwdInvalid = errors.New("the target directory is not usable")
	// ErrSessionExists means the import named a session id that already exists.
	ErrSessionExists = errors.New("the session already exists")
	// ErrSessionTransferInvalidRequest means the transfer request itself is
	// malformed (a missing session id, an unusable option).
	ErrSessionTransferInvalidRequest = errors.New("the session transfer request is invalid")
	// ErrSessionTransferPathInvalid means a path the transfer would use on the
	// runner's machine is missing or not usable (not absolute, no parent dir).
	ErrSessionTransferPathInvalid = errors.New("the session transfer path is not usable")
)

// SessionArchive is one session's complete file-level archive in neutral terms.
//
// Data is the complete archive byte stream (a `.tar.gz`; never serialized as
// JSON) and Size/SHA256 describe it, so a caller can show, verify or carry the
// archive without parsing it. SessionID and Cwd are the facts the archive's
// manifest and header record (the source session id and working directory) for
// display and preflight.
type SessionArchive struct {
	SessionID string `json:"session_id,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	Data      []byte `json:"-"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
}

// NewSessionArchive builds the descriptor of one complete archive: its size and
// lowercase-hex sha256 are computed from data.
func NewSessionArchive(sessionID, cwd string, data []byte) SessionArchive {
	sum := sha256.Sum256(data)
	return SessionArchive{
		SessionID: sessionID,
		Cwd:       cwd,
		Data:      data,
		Size:      int64(len(data)),
		SHA256:    hex.EncodeToString(sum[:]),
	}
}

// Validate reports whether the descriptor agrees with the bytes it carries.
func (a SessionArchive) Validate() error {
	if len(a.Data) == 0 {
		return fmt.Errorf("%w: no archive bytes", ErrSessionArchiveInvalid)
	}
	if a.Size != int64(len(a.Data)) {
		return fmt.Errorf("%w: size %d does not match %d bytes", ErrSessionArchiveInvalid, a.Size, len(a.Data))
	}
	sum := sha256.Sum256(a.Data)
	if a.SHA256 == "" || !strings.EqualFold(a.SHA256, hex.EncodeToString(sum[:])) {
		return fmt.Errorf("%w: sha256 %q does not match the bytes", ErrSessionArchiveInvalid, a.SHA256)
	}
	return nil
}

// SessionExportRequest asks a runner to export one session as its complete
// file-level archive. OperationID is the caller's operation identity: a
// non-empty id lets the adapter record progress and answer an idempotent retry
// from that record; empty runs the export without a record.
type SessionExportRequest struct {
	SessionID   string `json:"session_id"`
	OperationID string `json:"operation_id,omitempty"`
}

// SessionImportRequest asks a runner to materialize one session from a complete
// archive. Cwd is the target working directory; CreateCwd permits creating it
// when absent. SessionID optionally pins the new session id, which is what
// makes an idempotent retry of the same import safe; OperationID is the caller's
// operation identity (a retry of the same id reuses the pinned id and answers a
// succeeded import from its record instead of importing twice).
type SessionImportRequest struct {
	Archive     SessionArchive `json:"archive"`
	Cwd         string         `json:"cwd"`
	SessionID   string         `json:"session_id,omitempty"`
	OperationID string         `json:"operation_id,omitempty"`
	CreateCwd   bool           `json:"create_cwd,omitempty"`
}

// SessionDeleteRequest asks a runner to delete one session. OperationID is the
// caller's operation identity for the same progress/idempotency purpose as on
// export and import.
type SessionDeleteRequest struct {
	SessionID   string `json:"session_id"`
	OperationID string `json:"operation_id,omitempty"`
}

// SessionImportResult reports the session an import created.
type SessionImportResult struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd,omitempty"`
}

// SessionDeleteResult reports a delete: Deleted is false when the session was
// already absent (a repeated, idempotent delete).
type SessionDeleteResult struct {
	SessionID string `json:"session_id"`
	Deleted   bool   `json:"deleted"`
}

// SessionTransferKind names which transfer operation a progress record belongs
// to.
type SessionTransferKind string

const (
	SessionTransferExport SessionTransferKind = "export"
	SessionTransferImport SessionTransferKind = "import"
	SessionTransferDelete SessionTransferKind = "delete"
)

// SessionTransferState is the coarse state of one transfer operation.
type SessionTransferState string

const (
	SessionTransferRunning   SessionTransferState = "running"
	SessionTransferSucceeded SessionTransferState = "succeeded"
	SessionTransferFailed    SessionTransferState = "failed"
)

// SessionTransferPhase names the step within an operation.
type SessionTransferPhase string

const (
	SessionTransferPreparing    SessionTransferPhase = "preparing"
	SessionTransferTransferring SessionTransferPhase = "transferring"
	SessionTransferCommitting   SessionTransferPhase = "committing"
	SessionTransferSettled      SessionTransferPhase = "settled"
)

// SessionTransferProgress is the neutral record of one transfer operation, as
// the adapter layer keeps it: the caller's operation id (the idempotency key),
// the operation and its state, byte progress, attempts, the session it names,
// and a neutral failure classification when it failed.
//
// The adapter records it (chunking and retry are the adapter's own steps); the
// product layer reads it to show progress and to resume after a restart.
type SessionTransferProgress struct {
	OperationID  string               `json:"operation_id"`
	SourceID     string               `json:"source_id,omitempty"`
	Kind         SessionTransferKind  `json:"kind"`
	State        SessionTransferState `json:"state"`
	Phase        SessionTransferPhase `json:"phase,omitempty"`
	SessionID    string               `json:"session_id,omitempty"`
	Cwd          string               `json:"cwd,omitempty"`
	BytesDone    int64                `json:"bytes_done"`
	BytesTotal   int64                `json:"bytes_total"`
	Attempts     int                  `json:"attempts,omitempty"`
	FailureClass FailureClass         `json:"failure_class,omitempty"`
	Message      string               `json:"message,omitempty"`
	UpdatedAt    int64                `json:"updated_at,omitempty"`
}
