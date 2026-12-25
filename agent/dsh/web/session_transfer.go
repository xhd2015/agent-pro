package web

import (
	"context"
	"fmt"
	"strings"
)

// Session transfer: dsh-go's three file-level session operations.
//
// dsh-go's unit of transfer is one complete `.tar.gz` file on its own machine:
// session/export writes one archive to an absolute path, session/import
// materializes one from such a file, session/delete removes a session. Chunked
// streaming, progress and retries belong to the agent-pro adapter that calls
// these; the wire only carries paths and the archive's descriptors.

// SessionExportSummary describes the archive session/export wrote: its path,
// format, size and sha256, how many attachments are inside and which referenced
// ones were missing from the source home.
type SessionExportSummary struct {
	SessionID          string   `json:"sessionId"`
	Path               string   `json:"path"`
	Format             string   `json:"format"`
	Compression        string   `json:"compression"`
	Size               int64    `json:"size"`
	SHA256             string   `json:"sha256"`
	Attachments        int      `json:"attachments"`
	MissingAttachments []string `json:"missingAttachments"`
}

// SessionImportResult reports the session session/import created.
type SessionImportResult struct {
	SessionID          string `json:"sessionId"`
	Cwd                string `json:"cwd"`
	CwdChanged         bool   `json:"cwdChanged"`
	ContextInjected    bool   `json:"contextInjected"`
	AttachmentsWritten int    `json:"attachmentsWritten"`
	AttachmentsReused  int    `json:"attachmentsReused"`
	LastSeq            int64  `json:"lastSeq"`
}

// SessionDeleteResult reports whether session/delete found the session to
// remove; AlreadyAbsent is true for an already absent session (a safe repeat).
type SessionDeleteResult struct {
	SessionID     string `json:"sessionId"`
	Deleted       bool   `json:"deleted"`
	AlreadyAbsent bool   `json:"alreadyAbsent"`
}

// ExportSession writes one complete archive of sessionID to archivePath (an
// absolute path on the dsh-go machine) and returns its descriptor.
func (c Client) ExportSession(ctx context.Context, sessionID, archivePath string) (SessionExportSummary, error) {
	sessionID = strings.TrimSpace(sessionID)
	archivePath = strings.TrimSpace(archivePath)
	if sessionID == "" {
		return SessionExportSummary{}, fmt.Errorf("DSH session/export requires a session ID")
	}
	if archivePath == "" {
		return SessionExportSummary{}, fmt.Errorf("DSH session/export requires an archive path")
	}
	var out SessionExportSummary
	request := map[string]any{"sessionId": sessionID, "path": archivePath}
	if err := c.rpc(ctx, "session/export", map[string]any{"request": request}, &out); err != nil {
		return SessionExportSummary{}, err
	}
	return out, nil
}

// ImportSession materializes one session from the complete archive at
// archivePath (an absolute path on the dsh-go machine) into cwd. createCwd
// permits creating a missing cwd; a non-empty sessionID pins the new session id
// (the idempotent-retry hook).
func (c Client) ImportSession(ctx context.Context, archivePath, cwd, sessionID string, createCwd bool) (SessionImportResult, error) {
	archivePath = strings.TrimSpace(archivePath)
	cwd = strings.TrimSpace(cwd)
	if archivePath == "" {
		return SessionImportResult{}, fmt.Errorf("DSH session/import requires an archive path")
	}
	if cwd == "" {
		return SessionImportResult{}, fmt.Errorf("DSH session/import requires a target directory")
	}
	request := map[string]any{"path": archivePath, "cwd": cwd}
	if createCwd {
		request["createCwd"] = true
	}
	if sessionID = strings.TrimSpace(sessionID); sessionID != "" {
		request["sessionId"] = sessionID
	}
	var out SessionImportResult
	if err := c.rpc(ctx, "session/import", map[string]any{"request": request}, &out); err != nil {
		return SessionImportResult{}, err
	}
	return out, nil
}

// DeleteSession removes one session's files (and dsh-go's sidecar records keyed
// by its id). A session already absent answers AlreadyAbsent true.
func (c Client) DeleteSession(ctx context.Context, sessionID string) (SessionDeleteResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return SessionDeleteResult{}, fmt.Errorf("DSH session/delete requires a session ID")
	}
	var out SessionDeleteResult
	if err := c.rpc(ctx, "session/delete", map[string]any{"request": map[string]any{"sessionId": sessionID}}, &out); err != nil {
		return SessionDeleteResult{}, err
	}
	return out, nil
}
