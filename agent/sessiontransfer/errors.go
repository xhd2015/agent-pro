// Package sessiontransfer is the shared file-level session transfer core: it
// turns one DeepSeek Harness session into one complete archive file
// (dsh-session-archive/v1) and back, and deletes one, over a thin Store
// interface that a runner adapter supplies.
//
// It is the single implementation behind deepseek-harness-go's dsh-go HTTP and
// CLI transfer entry points, and the same code a Node deepseek-harness adapter
// can use by implementing Store. The archive format, the DSH log
// identity/cwd rewrite, attachment placement and path validation exist once.
//
// Deliberately NOT here: chunking, progress, cross-server operation ids,
// idempotent retry and anything product-level. The caller owns those; dsh-go's
// unit is one complete .tar.gz file, and the agent-pro adapter turns a complete
// file into a stream, chunks it, records progress and retries by its own
// operation id.
//
// This package must not import deepseek-harness-go: the runner modules depend
// on this package, not the other way around.
package sessiontransfer

import (
	"errors"
)

var (
	// ErrNotFound reports a session id the store does not hold.
	ErrNotFound = errors.New("sessiontransfer: session not found")
	// ErrSessionActive reports a session that is running or whose write lease
	// another process holds.
	ErrSessionActive = errors.New("sessiontransfer: session is running or in use")
	// ErrSessionExists reports an import target id that is already taken.
	ErrSessionExists = errors.New("sessiontransfer: session already exists")
	// ErrArchiveInvalid reports an archive that is incomplete, unreadable or
	// whose content does not match its manifest.
	ErrArchiveInvalid = errors.New("sessiontransfer: archive is invalid")
	// ErrCwdMissing reports an import target directory that does not exist and
	// was not asked to be created.
	ErrCwdMissing = errors.New("sessiontransfer: cwd does not exist")
	// ErrCwdInvalid reports an import target cwd that is not an absolute path.
	ErrCwdInvalid = errors.New("sessiontransfer: cwd must be an absolute path")
	// ErrPathInvalid reports an archive or export path that is not usable.
	ErrPathInvalid = errors.New("sessiontransfer: path is invalid")
	// ErrInvalidRequest reports a missing or malformed request field.
	ErrInvalidRequest = errors.New("sessiontransfer: invalid request")
)
