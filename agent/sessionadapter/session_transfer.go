package sessionadapter

import (
	"context"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SessionExporter is the optional capability of a runner adapter that can
// export one session as its complete file-level archive: a single
// `dsh-session-archive/v1` `.tar.gz` carrying the session log and its referenced
// attachments.
//
// The archive is the whole answer; chunked streaming, progress and retries are
// the adapter layer's own concern, not this interface's and not the runner's.
// A runner that cannot export implements nothing here and is refused through
// the Registry, never by a caller branching on runner kind.
type SessionExporter interface {
	ExportSession(ctx context.Context, req sessiondata.SessionExportRequest) (sessiondata.SessionArchive, error)
}

// SessionImporter is the optional capability of a runner adapter that can
// materialize one session from a complete file-level archive.
//
// ImportRequest.SessionID optionally pins the new session id so an idempotent
// retry of the same import lands on the same session rather than a second one,
// and ImportRequest.OperationID lets the adapter answer a repeated operation
// from its recorded progress instead of importing twice.
type SessionImporter interface {
	ImportSession(ctx context.Context, req sessiondata.SessionImportRequest) (sessiondata.SessionImportResult, error)
}

// SessionDeleter is the optional capability of a runner adapter that can delete
// one session through its store. A session already absent answers Deleted false
// rather than an error, so a repeated delete is idempotent.
type SessionDeleter interface {
	DeleteSession(ctx context.Context, req sessiondata.SessionDeleteRequest) (sessiondata.SessionDeleteResult, error)
}

// SessionTransferProgressReader is the optional capability of a runner adapter
// that records its file-level transfer operations' progress by operation id.
//
// A caller that supplied an OperationID on export/import/delete can read the
// recorded progress (and its terminal state) here after the fact, across a
// restart: the record is the adapter's durable one. found is false when the
// adapter holds no record for that operation.
type SessionTransferProgressReader interface {
	SessionTransferProgress(ctx context.Context, operationID string) (progress sessiondata.SessionTransferProgress, found bool, err error)
}

// SessionTransferCapabilities is the static capability set of one adapter for
// the file-level session transfer operations: export, import and delete.
type SessionTransferCapabilities struct {
	// Export reports SessionExporter.
	Export bool
	// Import reports SessionImporter.
	Import bool
	// Delete reports SessionDeleter.
	Delete bool
}

// SessionTransferSupport lets an adapter declare per-source support for the
// session transfer capability.
//
// One adapter implementation serves two sources whose backends differ (Node dsh
// and dsh-go share the dsh kind), and a Go interface cannot be implemented
// conditionally per source; an adapter that serves such sources implements this
// to answer for its own Source. The answer is authoritative for that Source: it
// may name an operation whose interface method has not landed yet, and a call
// before then is refused through the Registry with ErrUnsupportedRunner.
type SessionTransferSupport interface {
	SupportedSessionTransfer() SessionTransferCapabilities
}

// SessionTransferCapabilitiesOf answers what an adapter can do for its Source.
//
// An adapter that implements SessionTransferSupport declares the answer itself
// (per-source support). Otherwise the interfaces the adapter implements are the
// answer.
func SessionTransferCapabilitiesOf(adapter Adapter) SessionTransferCapabilities {
	if support, ok := adapter.(SessionTransferSupport); ok {
		return support.SupportedSessionTransfer()
	}
	_, export := adapter.(SessionExporter)
	_, importer := adapter.(SessionImporter)
	_, deleter := adapter.(SessionDeleter)
	return SessionTransferCapabilities{Export: export, Import: importer, Delete: deleter}
}
