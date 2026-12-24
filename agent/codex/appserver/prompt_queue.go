package appserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// The queued half of a thread's prompt surface: Codex keeps a queue of user
// submissions per thread (thread/queue/*) and can take input into the running
// turn (turn/steer). Both are the same vocabulary a DSH inbox has: a message
// that waits for the next turn, and one that joins the turn that is running.

// QueuedSubmission is one message a thread's own queue holds.
type QueuedSubmission struct {
	// ID is the server's own identity for the submission: queue/update and
	// queue/delete name it.
	ID string
	// Input is the message as it will become a user row.
	Input []UserInput
	// ClientUserMessageID is the caller's request id, which the committed user
	// item answers to as its clientId.
	ClientUserMessageID string
}

// TurnSteer adds input to the thread's running turn. expectedTurnID is the
// active turn the caller means: Codex refuses the call when another turn (or
// none) is active, so a message steered at a turn that just ended is refused
// instead of silently joining the next one.
func (c *Client) TurnSteer(ctx context.Context, threadID, expectedTurnID string, inputs []UserInput, clientUserMessageID string) (string, error) {
	threadID = strings.TrimSpace(threadID)
	expectedTurnID = strings.TrimSpace(expectedTurnID)
	if threadID == "" {
		return "", fmt.Errorf("codex thread id is required")
	}
	if expectedTurnID == "" {
		return "", fmt.Errorf("codex expected turn id is required")
	}
	params := map[string]any{
		"threadId":       threadID,
		"expectedTurnId": expectedTurnID,
		"input":          inputBlocks(inputs),
	}
	if id := strings.TrimSpace(clientUserMessageID); id != "" {
		params["clientUserMessageId"] = id
	}
	result, err := c.request(ctx, "turn/steer", params)
	if err != nil {
		return "", err
	}
	var body struct {
		TurnID string `json:"turnId"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return "", err
	}
	return body.TurnID, nil
}

// ActiveTurnID answers the turn the thread is running, if any.
//
// The newest turn of the thread is the running one: the turn list is ordered
// newest first, and a turn is active exactly while its status is inProgress.
func (c *Client) ActiveTurnID(ctx context.Context, threadID string) (string, error) {
	page, err := c.ThreadTurnsList(ctx, threadID, ThreadItemsParams{Limit: 1, SortDirection: "desc"}, "notLoaded")
	if err != nil {
		return "", err
	}
	for _, turn := range page.Data {
		if turn.Status == "inProgress" {
			return turn.ID, nil
		}
	}
	return "", nil
}

// ThreadQueueAdd appends one submission to the thread's queue. A thread that
// is idle dispatches it at once; one that is running holds it for the turn
// that follows.
func (c *Client) ThreadQueueAdd(ctx context.Context, threadID string, inputs []UserInput, clientUserMessageID string) (QueuedSubmission, error) {
	params := map[string]any{
		"threadId":            strings.TrimSpace(threadID),
		"input":               inputBlocks(inputs),
		"clientUserMessageId": strings.TrimSpace(clientUserMessageID),
	}
	result, err := c.request(ctx, "thread/queue/add", params)
	if err != nil {
		return QueuedSubmission{}, err
	}
	var body struct {
		QueuedSubmission json.RawMessage `json:"queuedSubmission"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return QueuedSubmission{}, err
	}
	return decodeQueuedSubmission(body.QueuedSubmission)
}

// ThreadQueueList lists the thread's queue, oldest first. cursor is the opaque
// cursor an earlier page answered, and an empty cursor starts at the head.
func (c *Client) ThreadQueueList(ctx context.Context, threadID, cursor string, limit int) ([]QueuedSubmission, string, error) {
	params := map[string]any{"threadId": strings.TrimSpace(threadID)}
	if cursor != "" {
		params["cursor"] = cursor
	}
	if limit > 0 {
		params["limit"] = limit
	}
	result, err := c.request(ctx, "thread/queue/list", params)
	if err != nil {
		return nil, "", err
	}
	// The page's data items ARE the submissions, flat, not wrapped in a key.
	var page struct {
		Data       []json.RawMessage `json:"data"`
		NextCursor *string           `json:"nextCursor"`
	}
	if err := json.Unmarshal(result, &page); err != nil {
		return nil, "", err
	}
	out := make([]QueuedSubmission, 0, len(page.Data))
	for _, raw := range page.Data {
		item, err := decodeQueuedSubmission(raw)
		if err != nil {
			return nil, "", err
		}
		out = append(out, item)
	}
	next := ""
	if page.NextCursor != nil {
		next = *page.NextCursor
	}
	return out, next, nil
}

// ThreadQueueUpdate replaces one queued submission's input.
func (c *Client) ThreadQueueUpdate(ctx context.Context, threadID, submissionID string, inputs []UserInput) (QueuedSubmission, error) {
	result, err := c.request(ctx, "thread/queue/update", map[string]any{
		"threadId":           strings.TrimSpace(threadID),
		"queuedSubmissionId": strings.TrimSpace(submissionID),
		"input":              inputBlocks(inputs),
	})
	if err != nil {
		return QueuedSubmission{}, err
	}
	var body struct {
		QueuedSubmission json.RawMessage `json:"queuedSubmission"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return QueuedSubmission{}, err
	}
	return decodeQueuedSubmission(body.QueuedSubmission)
}

// ThreadQueueDelete drops one queued submission.
func (c *Client) ThreadQueueDelete(ctx context.Context, threadID, submissionID string) (bool, error) {
	result, err := c.request(ctx, "thread/queue/delete", map[string]any{
		"threadId":           strings.TrimSpace(threadID),
		"queuedSubmissionId": strings.TrimSpace(submissionID),
	})
	if err != nil {
		return false, err
	}
	var body struct {
		Deleted bool `json:"deleted"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return false, err
	}
	return body.Deleted, nil
}

// decodeQueuedSubmission reads one submission from the wire. The input blocks
// are the same shape turn/start sends, so the decoder is the encoder's mirror.
func decodeQueuedSubmission(raw json.RawMessage) (QueuedSubmission, error) {
	if len(raw) == 0 {
		return QueuedSubmission{}, nil
	}
	var body struct {
		ID                  string            `json:"id"`
		Input               []json.RawMessage `json:"input"`
		ClientUserMessageID string            `json:"clientUserMessageId"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return QueuedSubmission{}, err
	}
	inputs, err := decodeInputBlocks(body.Input)
	if err != nil {
		return QueuedSubmission{}, err
	}
	return QueuedSubmission{ID: body.ID, Input: inputs, ClientUserMessageID: body.ClientUserMessageID}, nil
}

// decodeInputBlocks mirrors inputBlocks: text and image blocks come back as the
// two kinds eluc sends.
func decodeInputBlocks(raw []json.RawMessage) ([]UserInput, error) {
	out := make([]UserInput, 0, len(raw))
	for _, one := range raw {
		var block struct {
			Type string `json:"type"`
			Text string `json:"text"`
			URL  string `json:"url"`
		}
		if err := json.Unmarshal(one, &block); err != nil {
			return nil, err
		}
		switch block.Type {
		case "text":
			out = append(out, UserInput{Type: "text", Text: block.Text})
		case "image":
			out = append(out, UserInput{Type: "image", URL: block.URL})
		}
	}
	return out, nil
}
