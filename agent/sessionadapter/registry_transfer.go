package sessionadapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// ExportSession exports one session's complete file-level archive through the
// adapter bound to that source. A runner without the capability answers
// ErrUnsupportedRunner; an unconfigured id is ErrUnknownSource.
//
// The returned archive must carry its size and sha256, and both must agree with
// its bytes: the Registry validates the descriptor rather than trusting it.
func (r *Registry) ExportSession(ctx context.Context, sourceID string, req sessiondata.SessionExportRequest) (sessiondata.SessionArchive, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SessionArchive{}, err
	}
	if !SessionTransferCapabilitiesOf(adapter).Export {
		return sessiondata.SessionArchive{}, fmt.Errorf("%w: session export for %s", ErrUnsupportedRunner, sourceID)
	}
	exporter, ok := adapter.(SessionExporter)
	if !ok {
		return sessiondata.SessionArchive{}, fmt.Errorf("%w: session export for %s", ErrUnsupportedRunner, sourceID)
	}
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.OperationID = strings.TrimSpace(req.OperationID)
	if req.SessionID == "" {
		return sessiondata.SessionArchive{}, fmt.Errorf("sessionadapter: session export needs a session id")
	}
	archive, err := exporter.ExportSession(ctx, req)
	if err != nil {
		return sessiondata.SessionArchive{}, err
	}
	if err := archive.Validate(); err != nil {
		return sessiondata.SessionArchive{}, err
	}
	return archive, nil
}

// ImportSession materializes one session from a complete file-level archive
// through the adapter bound to that source. The archive descriptor is validated
// before the adapter is consulted; a runner without the capability answers
// ErrUnsupportedRunner.
func (r *Registry) ImportSession(ctx context.Context, sourceID string, req sessiondata.SessionImportRequest) (sessiondata.SessionImportResult, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SessionImportResult{}, err
	}
	if !SessionTransferCapabilitiesOf(adapter).Import {
		return sessiondata.SessionImportResult{}, fmt.Errorf("%w: session import for %s", ErrUnsupportedRunner, sourceID)
	}
	importer, ok := adapter.(SessionImporter)
	if !ok {
		return sessiondata.SessionImportResult{}, fmt.Errorf("%w: session import for %s", ErrUnsupportedRunner, sourceID)
	}
	if err := req.Archive.Validate(); err != nil {
		return sessiondata.SessionImportResult{}, err
	}
	req.Cwd = strings.TrimSpace(req.Cwd)
	if req.Cwd == "" {
		return sessiondata.SessionImportResult{}, fmt.Errorf("%w: no target directory", sessiondata.ErrSessionCwdInvalid)
	}
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.OperationID = strings.TrimSpace(req.OperationID)
	return importer.ImportSession(ctx, req)
}

// DeleteSession deletes one session through the adapter bound to that source. A
// runner without the capability answers ErrUnsupportedRunner; a session already
// absent answers Deleted false rather than an error.
func (r *Registry) DeleteSession(ctx context.Context, sourceID string, req sessiondata.SessionDeleteRequest) (sessiondata.SessionDeleteResult, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SessionDeleteResult{}, err
	}
	if !SessionTransferCapabilitiesOf(adapter).Delete {
		return sessiondata.SessionDeleteResult{}, fmt.Errorf("%w: session delete for %s", ErrUnsupportedRunner, sourceID)
	}
	deleter, ok := adapter.(SessionDeleter)
	if !ok {
		return sessiondata.SessionDeleteResult{}, fmt.Errorf("%w: session delete for %s", ErrUnsupportedRunner, sourceID)
	}
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.OperationID = strings.TrimSpace(req.OperationID)
	if req.SessionID == "" {
		return sessiondata.SessionDeleteResult{}, fmt.Errorf("sessionadapter: session delete needs a session id")
	}
	return deleter.DeleteSession(ctx, req)
}

// SessionTransferCapabilities answers what one source's adapter declares for the
// file-level session transfer operations. An unknown source or an adapter
// without the capability answers the zero set.
func (r *Registry) SessionTransferCapabilities(sourceID string) SessionTransferCapabilities {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return SessionTransferCapabilities{}
	}
	return SessionTransferCapabilitiesOf(adapter)
}

// SessionTransferProgress reads one recorded transfer operation from the
// adapter bound to that source. found is false when the adapter holds no record
// for the operation; an adapter that records no progress answers
// ErrUnsupportedRunner, and an unconfigured source id is ErrUnknownSource.
func (r *Registry) SessionTransferProgress(ctx context.Context, sourceID, operationID string) (sessiondata.SessionTransferProgress, bool, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SessionTransferProgress{}, false, err
	}
	reader, ok := adapter.(SessionTransferProgressReader)
	if !ok {
		return sessiondata.SessionTransferProgress{}, false, fmt.Errorf("%w: session transfer progress for %s", ErrUnsupportedRunner, sourceID)
	}
	operationID = strings.TrimSpace(operationID)
	if operationID == "" {
		return sessiondata.SessionTransferProgress{}, false, fmt.Errorf("sessionadapter: session transfer progress needs an operation id")
	}
	return reader.SessionTransferProgress(ctx, operationID)
}
