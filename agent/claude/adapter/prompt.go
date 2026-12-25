package adapter

import (
	"context"
	"fmt"
	"strings"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Send delivers one user message into a Claude session.
//
// The first message of a brand-new session starts a process with --session-id;
// a session with a resumable transcript continues with --resume. The process is
// one turn long: the prompt's client identity is its user-message uuid, and the
// adapter returns as soon as Claude acknowledges the message through stdout
// (--replay-user-messages) or the result itself. The turn keeps running under
// the adapter's turn table so Activity and subscriptions see its transitions.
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

	if err := a.waitForIdleTurn(ctx, sessionID); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	if _, found, err := a.findCommittedByUUID(ctx, sessionID, messageUUID); err != nil {
		return sessiondata.PromptReceipt{}, err
	} else if found {
		return sessiondata.PromptReceipt{RequestID: requestID, TurnID: messageUUID}, nil
	}

	path, hasTranscript := claudesessions.TranscriptPath(a.home, sessionID)
	resume := false
	workspace, permissionMode, model := "", "", ""
	if hasTranscript {
		scan, err := claudesessions.Scan(path)
		if err != nil {
			return sessiondata.PromptReceipt{}, err
		}
		workspace = strings.TrimSpace(scan.Meta.Workspace)
		permissionMode = strings.TrimSpace(scan.Meta.PermissionMode)
		resume = claudesessions.FindResumable(a.home, sessionID)
		if workspace == "" {
			return sessiondata.PromptReceipt{}, fmt.Errorf("claude session %q has no workspace in its transcript", sessionID)
		}
	} else {
		lease := a.leaseOf(sessionID)
		if lease == nil {
			return sessiondata.PromptReceipt{}, fmt.Errorf("claude session %q: %w", sessionID, sessiondata.ErrPromptSessionNotFound)
		}
		workspace = lease.Dir
		permissionMode = lease.PermissionMode
		model = lease.Model
	}
	if permissionMode == "" {
		permissionMode = defaultPermissionMode
	}
	if originalRequestID != "" {
		a.identities.put(sessionID, messageUUID, originalRequestID)
	}
	if _, err := a.startTurn(ctx, turnInput{
		sessionID:      sessionID,
		workspace:      workspace,
		messageUUID:    messageUUID,
		text:           p.Text,
		images:         p.Images,
		resume:         resume,
		model:          model,
		permissionMode: permissionMode,
	}); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	if !hasTranscript {
		a.mu.Lock()
		delete(a.leases, sessionID)
		a.mu.Unlock()
	}
	return sessiondata.PromptReceipt{RequestID: requestID, TurnID: messageUUID}, nil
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
