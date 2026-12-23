package adapter

import (
	"context"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SteerPending steers one message already queued for a next turn into the
// running turn, addressed by the caller's RequestID.
//
// The adapter maps the request identity to the runner's own queue item through
// its fold, and answers the four states a caller can act on:
//
//   - a next-turn item is moved to next-step through session/updateQueue;
//   - one already in next-step is an idempotent success;
//   - one a turn already claimed but has not committed yet is in-progress;
//   - one already committed answers that row instead of delivering again.
//
// A request id the session never accepted is ErrPendingPromptNotFound.
func (a *Adapter) SteerPending(ctx context.Context, sessionID, requestID string) (sessiondata.SteerResult, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SteerResult{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	requestID = strings.TrimSpace(requestID)
	if sessionID == "" || requestID == "" {
		return sessiondata.SteerResult{}, sessiondata.ErrPendingPromptNotFound
	}
	if a.fold != nil {
		if snap, ok := a.fold(a.src, sessionID); ok {
			facts := folds.Facts(snap)
			for _, item := range facts.Queue {
				if strings.TrimSpace(item.RPCID) != requestID {
					continue
				}
				if item.Target == sessiondata.QueueTargetNextStep {
					return sessiondata.SteerResult{
						RequestID: requestID,
						Status:    sessiondata.SteerAlreadySteered,
						Pending: &sessiondata.PendingPrompt{
							RequestID: requestID,
							Text:      item.Text,
							State:     sessiondata.PendingPromptSteered,
						},
					}, nil
				}
				if err := a.steerQueueItem(ctx, sessionID, item.ID); err != nil {
					return sessiondata.SteerResult{}, err
				}
				return sessiondata.SteerResult{
					RequestID: requestID,
					Status:    sessiondata.SteerSteered,
					Pending: &sessiondata.PendingPrompt{
						RequestID: requestID,
						Text:      item.Text,
						State:     sessiondata.PendingPromptSteered,
					},
				}, nil
			}
			if facts.Steering != nil {
				for _, inFlight := range facts.Steering.InFlightRPCIDs {
					if strings.TrimSpace(inFlight) == requestID {
						return sessiondata.SteerResult{
							RequestID: requestID,
							Status:    sessiondata.SteerInProgress,
						}, nil
					}
				}
			}
		}
	}
	if committed, ok, err := a.FindCommittedPrompt(ctx, sessionID, requestID); err == nil && ok {
		return sessiondata.SteerResult{
			RequestID: requestID,
			Status:    sessiondata.SteerSent,
			Message:   &committed,
		}, nil
	}
	return sessiondata.SteerResult{}, sessiondata.ErrPendingPromptNotFound
}

func (a *Adapter) steerQueueItem(ctx context.Context, sessionID, itemID string) error {
	return a.updateQueueItem(ctx, sessionID, itemID, map[string]any{"kind": "steer"})
}
