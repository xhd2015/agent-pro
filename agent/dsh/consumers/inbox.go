package consumers

import (
	"encoding/json"
	"slices"
	"strings"
)

// InboxID identifies the projection of messages still queued for a turn or step.
const InboxID = "inbox"

// InboxState holds the visible queues. Claims and their restoration affect these
// queues only through splices. Invalid means a stored splice could not be applied.
type InboxState struct {
	NextTurn []InboxItem `json:"nextTurn,omitempty"`
	NextStep []InboxItem `json:"nextStep,omitempty"`
	Invalid  bool        `json:"invalid,omitempty"`
}

// InboxItem retains the fields a queue preview can show, without attachment data.
type InboxItem struct {
	ID     string `json:"id"`
	Text   string `json:"text,omitempty"`
	Images int    `json:"images,omitempty"`
	Files  int    `json:"files,omitempty"`
	RPCID  string `json:"rpcId,omitempty"`
}

type inboxSplice struct {
	Target       string `json:"target"`
	Start        *int   `json:"start"`
	RemovedCount int    `json:"removedCount"`
	Inserted     []struct {
		ID      string `json:"id"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Source struct {
			RPCID string `json:"rpcId"`
		} `json:"source"`
	} `json:"inserted"`
}

// Inbox folds the durable queue splices shared by DSH and dsh-go. A malformed
// splice invalidates just the queues; unrelated projections can still catch up.
func Inbox() Consumer {
	return &Typed[InboxState]{
		Name:  InboxID,
		Ver:   1,
		Watch: []string{"agent/inbox/spliced"},
		Apply: func(state *InboxState, ev Event, _ Point) error {
			if !state.Invalid && !state.applySplice(ev.Data) {
				*state = InboxState{Invalid: true}
			}
			return nil
		},
	}
}

func (s *InboxState) applySplice(data []byte) bool {
	var splice inboxSplice
	if json.Unmarshal(data, &splice) != nil || splice.Start == nil || splice.Inserted == nil {
		return false
	}
	var queue *[]InboxItem
	switch splice.Target {
	case "next-turn":
		queue = &s.NextTurn
	case "next-step":
		queue = &s.NextStep
	default:
		return false
	}
	start := *splice.Start
	if start < 0 || start > len(*queue) || splice.RemovedCount < 0 || splice.RemovedCount > len(*queue)-start {
		return false
	}

	inserted := make([]InboxItem, 0, len(splice.Inserted))
	for _, message := range splice.Inserted {
		item := InboxItem{ID: message.ID, RPCID: message.Source.RPCID}
		var text strings.Builder
		for _, block := range message.Content {
			switch block.Type {
			case "text":
				text.WriteString(block.Text)
			case "image":
				item.Images++
			case "file":
				item.Files++
			}
		}
		item.Text = strings.TrimSpace(text.String())
		inserted = append(inserted, item)
	}
	*queue = slices.Replace(*queue, start, start+splice.RemovedCount, inserted...)
	ids := make(map[string]struct{}, len(s.NextTurn)+len(s.NextStep))
	for _, list := range [2][]InboxItem{s.NextTurn, s.NextStep} {
		for _, item := range list {
			if _, duplicate := ids[item.ID]; item.ID == "" || duplicate {
				return false
			}
			ids[item.ID] = struct{}{}
		}
	}
	return true
}
