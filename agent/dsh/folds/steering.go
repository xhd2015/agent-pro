package folds

import (
	"encoding/json"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
)

// SteeringID is the consumer that tells a steered message from a prompt that
// opened a turn.
//
// DSH draws the difference from the same evidence: a message a running turn
// claimed for its next step is a `steering` node, and one claimed to open a turn
// is an ordinary `user` node (ui-chat conversation-nodes/message.ts reads the
// claim state it folds from agent/inbox/spliced). The log is the only place that
// distinction survives, so this fold replays it: a next-step claim marks the ids
// it removed, and the user/message that later carries one of them is steered.
//
// It is eluc's own consumer rather than a dsh-go projection on purpose: DSH has
// no such field on the wire, and inventing one would be a difference, not parity.
const SteeringID = "dsh/steering"

// dshSteeringState is what the fold accumulates: the two queues by id, the ids
// claimed for a step, and the seqs of the messages they became.
type dshSteeringState struct {
	// SteeredSeqs are the transcript offsets of steered user messages, in order.
	SteeredSeqs []int64 `json:"steeredSeqs,omitempty"`
	// NextTurn and NextStep reconstruct the queues the way the session fold does:
	// a splice names positions and a count, never the identities it removed.
	NextTurn []string `json:"nextTurn,omitempty"`
	NextStep []string `json:"nextStep,omitempty"`
	// Claimed holds the ids a next-step claim removed, waiting for the user/message
	// that commits them. A claim whose turn never reached the message leaves them
	// here and nothing is marked, which is the honest outcome.
	Claimed []string `json:"claimed,omitempty"`
	// QueuedRPCIDs remembers the prompt identity each queued message carries, so
	// a claim can be reported by RequestID after the message left the inbox.
	QueuedRPCIDs map[string]string `json:"queuedRpcIds,omitempty"`
	// InFlightRPCs are the RequestIDs of messages a turn already claimed (to open
	// its turn or to join its next step) whose committed row has not landed yet.
	InFlightRPCs map[string]string `json:"inFlightRpcIds,omitempty"`
}

// Steering registers the steering fold.
func Steering() consumers.Consumer {
	return &consumers.Typed[dshSteeringState]{
		Name:  SteeringID,
		Ver:   2,
		Watch: []string{"agent/inbox/spliced", "user/message"},
		Apply: foldDshSteering,
	}
}

// foldDshSteering applies one row. A payload it cannot read is skipped: one
// malformed row must not fail the whole session's fold.
func foldDshSteering(state *dshSteeringState, ev consumers.Event, _ consumers.Point) error {
	switch ev.Type {
	case "agent/inbox/spliced":
		var splice struct {
			Target       string `json:"target"`
			Start        int    `json:"start"`
			RemovedCount int    `json:"removedCount"`
			Inserted     []struct {
				ID     string `json:"id"`
				Source struct {
					RPCID string `json:"rpcId"`
				} `json:"source"`
			} `json:"inserted"`
			Outcome string `json:"outcome"`
		}
		if json.Unmarshal(ev.Data, &splice) != nil {
			return nil
		}
		queue := &state.NextTurn
		if splice.Target == "next-step" {
			queue = &state.NextStep
		}
		length := len(*queue)
		start := splice.Start
		if start < 0 || start > length {
			return nil
		}
		removed := splice.RemovedCount
		if removed < 0 || start+removed > length {
			return nil
		}
		gone := append([]string(nil), (*queue)[start:start+removed]...)
		inserted := make([]string, 0, len(splice.Inserted))
		for _, message := range splice.Inserted {
			inserted = append(inserted, message.ID)
		}
		isClaim := removed > 0 && len(splice.Inserted) == 0 && splice.Outcome != "canceled"
		if isClaim && state.InFlightRPCs == nil {
			state.InFlightRPCs = map[string]string{}
		}
		for _, id := range gone {
			if rpcID := state.QueuedRPCIDs[id]; rpcID != "" {
				if isClaim {
					state.InFlightRPCs[id] = rpcID
				}
				delete(state.QueuedRPCIDs, id)
			}
		}
		for _, message := range splice.Inserted {
			rpcID := strings.TrimSpace(message.Source.RPCID)
			if rpcID == "" {
				continue
			}
			if state.QueuedRPCIDs == nil {
				state.QueuedRPCIDs = map[string]string{}
			}
			state.QueuedRPCIDs[message.ID] = rpcID
		}
		next := make([]string, 0, length-removed+len(inserted))
		next = append(next, (*queue)[:start]...)
		next = append(next, inserted...)
		next = append(next, (*queue)[start+removed:]...)
		*queue = next
		// A claim is a removal that does not say it was a cancellation; only a
		// next-step claim makes the message steered.
		if splice.Target == "next-step" && isClaim {
			state.Claimed = append(state.Claimed, gone...)
		}
	case "user/message":
		var message struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(ev.Data, &message) != nil || message.ID == "" {
			return nil
		}
		delete(state.InFlightRPCs, message.ID)
		delete(state.QueuedRPCIDs, message.ID)
		for i, claimed := range state.Claimed {
			if claimed != message.ID {
				continue
			}
			state.SteeredSeqs = append(state.SteeredSeqs, ev.Seq)
			state.Claimed = append(state.Claimed[:i], state.Claimed[i+1:]...)
			break
		}
	}
	return nil
}

// dshSteeringSeqsFrom reads the folded steered offsets out of a snapshot.
