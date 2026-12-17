package adapter

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Describe reports the session's event log location and encoding.
func (a *Adapter) Describe(ctx context.Context, sessionID string) (sessiondata.SessionDescriptor, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionDescriptor{}, err
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiondata.SessionDescriptor{}, err
	}
	summary, err := store.Header(sessionID)
	if err != nil {
		return sessiondata.SessionDescriptor{}, err
	}
	format := sessiondata.FormatJSONL
	if strings.EqualFold(strings.TrimSpace(summary.Encoding), "zstd") {
		format = sessiondata.FormatJSONLZstd
	}
	return sessiondata.SessionDescriptor{
		SessionDir:     filepath.Dir(summary.Path),
		EventsFile:     summary.Path,
		Format:         format,
		FormatVersion:  summary.FormatVersion,
		SizeBytes:      summary.SizeBytes,
		FileModifiedAt: summary.UpdatedAt,
	}, nil
}
