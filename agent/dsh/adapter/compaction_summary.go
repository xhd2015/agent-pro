package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.CompactionSummaryReader = (*Adapter)(nil)

// CompactionSummary answers one compaction fold's summary text from the
// session's DSH daemon.
//
// The fold is addressed by the identity the transcript row carries: the
// manual /compact's command id or the automatic checkpoint's compaction id.
// The daemon reads the session log and answers the text alone, which is why
// this is one RPC and not a transcript page.
func (a *Adapter) CompactionSummary(ctx context.Context, sessionID string, address sessiondata.CompactionAddress) (sessiondata.CompactionSummary, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.CompactionSummary{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.CompactionSummary{}, fmt.Errorf("session is required")
	}
	if err := sessionadapter.ValidateCompactionAddress(address); err != nil {
		return sessiondata.CompactionSummary{}, err
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.CompactionSummary{}, err
	}
	out, err := client.CompactionSummary(ctx, sessionID,
		strings.TrimSpace(string(address.CompactionID)),
		strings.TrimSpace(string(address.SourceCommandID)))
	if err != nil {
		var rpcErr *dshweb.RPCError
		if errors.As(err, &rpcErr) && strings.TrimSpace(rpcErr.Code) == "session/not-found" {
			if detail := strings.TrimSpace(rpcErr.Message); detail != "" {
				return sessiondata.CompactionSummary{}, fmt.Errorf("%w: %s", sessiondata.ErrCompactionSummaryNotFound, detail)
			}
			return sessiondata.CompactionSummary{}, fmt.Errorf("%w: %s", sessiondata.ErrCompactionSummaryNotFound, sessionID)
		}
		return sessiondata.CompactionSummary{}, err
	}
	text := strings.TrimSpace(out.Summary)
	if text == "" {
		return sessiondata.CompactionSummary{}, fmt.Errorf("%w: %s", sessiondata.ErrCompactionSummaryUnavailable, sessionID)
	}
	return sessiondata.CompactionSummary{Text: text}, nil
}
