package adapter

import "github.com/xhd2015/agent-pro/agent/sessionadapter"

var _ sessionadapter.SessionTransferSupport = (*Adapter)(nil)

// SupportedSessionTransfer reports whether this source's backend serves the
// file-level session transfer endpoints (session/export, session/import,
// session/delete). Only the source knows: dsh and dsh-go share this adapter and
// only dsh-go serves them, so the caller sets Source.SessionTransfer.
//
// The SessionExporter / SessionImporter / SessionDeleter methods land in the
// next step; until then a transfer call is refused through the Registry with
// ErrUnsupportedRunner, and the capability answer is the source's declaration.
func (a *Adapter) SupportedSessionTransfer() sessionadapter.SessionTransferCapabilities {
	return sessionadapter.SessionTransferCapabilities{
		Export: a.src.SessionTransfer,
		Import: a.src.SessionTransfer,
		Delete: a.src.SessionTransfer,
	}
}
