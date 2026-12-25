package adapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Send delivers one user message into a Claude session.
//
// The first message of a brand-new session starts the session's long-lived
// process with --session-id; a session with a resumable transcript starts one
// with --resume. Later messages reuse that process. The prompt's client identity
// is its user-message uuid, and Send returns as soon as Claude acknowledges the
// message through stdout (--replay-user-messages) or the result itself.
func (a *Adapter) Send(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.PromptReceipt{}, fmt.Errorf("claude session id is required: %w", sessiondata.ErrPromptSessionNotFound)
	}
	if strings.TrimSpace(p.Text) == "" && len(p.Images) == 0 {
		return sessiondata.PromptReceipt{}, fmt.Errorf("claude prompt is empty")
	}
	originalRequestID := strings.TrimSpace(p.RequestID)
	requestID := originalRequestID
	if requestID == "" {
		requestID = newUUID()
	}
	messageUUID := normalizeMessageUUID(requestID)

	if _, found, err := a.findCommittedByUUID(ctx, sessionID, messageUUID); err != nil {
		return sessiondata.PromptReceipt{}, err
	} else if found {
		return sessiondata.PromptReceipt{RequestID: requestID, TurnID: messageUUID}, nil
	}

	op := a.sessionOp(sessionID)
	op.Lock()
	defer op.Unlock()

	if s := a.liveFor(sessionID); s != nil && s.activeTurn() != nil {
		in, hasTranscript, err := a.prepareTurn(sessionID, messageUUID, p.Text, p.Images)
		if err != nil {
			return sessiondata.PromptReceipt{}, err
		}
		if originalRequestID != "" {
			a.identities.put(sessionID, messageUUID, originalRequestID)
		}
		if _, err := a.startQueuedTurn(ctx, in, false); err != nil {
			return sessiondata.PromptReceipt{}, err
		}
		if !hasTranscript {
			a.mu.Lock()
			delete(a.leases, sessionID)
			a.mu.Unlock()
		}
		return sessiondata.PromptReceipt{RequestID: requestID, TurnID: messageUUID}, nil
	}
	if err := a.waitForIdleTurn(ctx, sessionID); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	if _, found, err := a.findCommittedByUUID(ctx, sessionID, messageUUID); err != nil {
		return sessiondata.PromptReceipt{}, err
	} else if found {
		return sessiondata.PromptReceipt{RequestID: requestID, TurnID: messageUUID}, nil
	}

	in, hasTranscript, err := a.prepareTurn(sessionID, messageUUID, p.Text, p.Images)
	if err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	if originalRequestID != "" {
		a.identities.put(sessionID, messageUUID, originalRequestID)
	}
	if _, err := a.startTurn(ctx, in); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	if !hasTranscript {
		a.mu.Lock()
		delete(a.leases, sessionID)
		a.mu.Unlock()
	}
	return sessiondata.PromptReceipt{RequestID: requestID, TurnID: messageUUID}, nil
}

// SendSteer delivers one user message with priority now to the running turn.
func (a *Adapter) SendSteer(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if s := a.liveFor(sessionID); s == nil || s.activeTurn() == nil {
		return a.Send(ctx, sessionID, p)
	}
	if strings.TrimSpace(p.Text) == "" && len(p.Images) == 0 {
		return sessiondata.PromptReceipt{}, fmt.Errorf("claude prompt is empty")
	}
	requestID := strings.TrimSpace(p.RequestID)
	if requestID == "" {
		requestID = newUUID()
	}
	messageUUID := normalizeMessageUUID(requestID)
	if _, found, err := a.findCommittedByUUID(ctx, sessionID, messageUUID); err != nil {
		return sessiondata.PromptReceipt{}, err
	} else if found {
		return sessiondata.PromptReceipt{RequestID: requestID, TurnID: messageUUID}, nil
	}
	op := a.sessionOp(sessionID)
	op.Lock()
	defer op.Unlock()
	in, hasTranscript, err := a.prepareTurn(sessionID, messageUUID, p.Text, p.Images)
	if err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	if p.RequestID != "" {
		a.identities.put(sessionID, messageUUID, p.RequestID)
	}
	if _, err := a.startQueuedTurn(ctx, in, true); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	if !hasTranscript {
		a.mu.Lock()
		delete(a.leases, sessionID)
		a.mu.Unlock()
	}
	return sessiondata.PromptReceipt{RequestID: requestID, TurnID: messageUUID}, nil
}

func (a *Adapter) startQueuedTurn(ctx context.Context, in turnInput, steer bool) (*turn, error) {
	line, err := buildPromptLineWithPriority(in.messageUUID, in.text, in.images, func() string {
		if steer {
			return "now"
		}
		return ""
	}())
	if err != nil {
		return nil, err
	}
	op := a.sessionOp(in.sessionID)
	s, err := a.ensureLiveSession(in, op)
	if err != nil {
		return nil, err
	}
	if steer {
		if active := s.activeTurn(); active != nil {
			active.markInterrupted()
		}
	}
	turnCtx, cancel := context.WithCancel(context.Background())
	t := &turn{
		adapter:     a,
		sessionID:   in.sessionID,
		workspace:   in.workspace,
		messageUUID: in.messageUUID,
		ctx:         turnCtx,
		cancel:      cancel,
		ack:         make(chan error, 1),
		done:        make(chan struct{}),
		state:       turnState{kind: sessiondata.Thinking, detail: "thinking", live: true},
	}
	if steer {
		s.mu.Lock()
		s.steers = append(s.steers, t)
		s.mu.Unlock()
	} else {
		s.mu.Lock()
		s.queue = append(s.queue, t)
		s.mu.Unlock()
	}
	if err := s.writeLine(line); err != nil {
		s.mu.Lock()
		if steer {
			for i, q := range s.steers {
				if q == t {
					s.steers = append(s.steers[:i], s.steers[i+1:]...)
					break
				}
			}
		} else {
			for i, q := range s.queue {
				if q == t {
					s.queue = append(s.queue[:i], s.queue[i+1:]...)
					break
				}
			}
		}
		s.mu.Unlock()
		t.finish()
		return nil, fmt.Errorf("%w: write queued prompt: %v", sessiondata.ErrPromptServiceUnavailable, err)
	}
	go t.watchCommitted()
	return t, nil
}

// FindCommittedPrompt answers whether a RequestID already became a committed
// user row in this session's transcript.
func (a *Adapter) FindCommittedPrompt(ctx context.Context, sessionID, requestID string) (sessiondata.Message, bool, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return sessiondata.Message{}, false, nil
	}
	msg, found, err := a.findCommittedByUUID(ctx, strings.TrimSpace(sessionID), normalizeMessageUUID(requestID))
	if err != nil || !found {
		return sessiondata.Message{}, found, err
	}
	msg.RequestID = requestID
	return msg, true, nil
}

func (a *Adapter) leaseOf(sessionID string) *lease {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.leases[sessionID]
}
