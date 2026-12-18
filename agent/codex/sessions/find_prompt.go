package sessions

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// FindCommittedPrompt answers the committed user row a client-minted request id
// already became on this Codex session.
//
// The app-server path carries the id on the thread item (`clientId`); a rollout
// written by a client that recorded it keeps the same field on the user message
// payload. A rollout with no id on the row is a miss, which the prompt queue's
// own committed tombstones cover. A read failure is an error, never a "not
// found": the caller must not mistake an unreadable rollout for a message that
// was never sent.
func FindCommittedPrompt(codexHome, sessionID, requestID string) (sessiondata.Message, bool, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return sessiondata.Message{}, false, nil
	}
	path, err := Find(codexHome, sessionID)
	if err != nil {
		return sessiondata.Message{}, false, err
	}
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return sessiondata.Message{}, false, nil
		}
		return sessiondata.Message{}, false, err
	}
	defer file.Close()
	sc := newRolloutScanner(file)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row struct {
			Type      string          `json:"type"`
			Timestamp string          `json:"timestamp"`
			Payload   json.RawMessage `json:"payload"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		var payload struct {
			Type      string `json:"type"`
			Role      string `json:"role"`
			ClientID  string `json:"client_id"`
			ClientID2 string `json:"clientId"`
			Message   string `json:"message"`
		}
		if json.Unmarshal(row.Payload, &payload) != nil {
			continue
		}
		id := strings.TrimSpace(payload.ClientID)
		if id == "" {
			id = strings.TrimSpace(payload.ClientID2)
		}
		if id != requestID {
			continue
		}
		text := strings.TrimSpace(payload.Message)
		if payload.Type == "message" && strings.EqualFold(payload.Role, "user") {
			var msg responseItemPayload
			if json.Unmarshal(row.Payload, &msg) == nil {
				if value := strings.TrimSpace(chatResponseItemText(msg)); value != "" {
					text = UserMessageText(value)
				}
			}
		}
		return sessiondata.Message{
			Kind:      "user",
			Text:      text,
			RequestID: requestID,
			Time:      parseRolloutTimestamp(row.Timestamp).UnixMilli(),
		}, true, nil
	}
	if err := sc.Err(); err != nil {
		return sessiondata.Message{}, false, err
	}
	return sessiondata.Message{}, false, nil
}
