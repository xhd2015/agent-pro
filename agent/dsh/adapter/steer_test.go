package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var (
	_ sessionadapter.PromptSender          = (*Adapter)(nil)
	_ sessionadapter.PromptSteerSender     = (*Adapter)(nil)
	_ sessionadapter.PendingPromptSteerer  = (*Adapter)(nil)
	_ sessionadapter.CommittedPromptFinder = (*Adapter)(nil)
)

func snapshotWith(t *testing.T, values map[string]any) sessiondata.FoldSnapshot {
	t.Helper()
	snap := sessiondata.FoldSnapshot{SessionID: "s-1", CaughtUp: true, Fresh: true, Values: map[string]json.RawMessage{}}
	for id, value := range values {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal %s: %v", id, err)
		}
		snap.Values[id] = raw
	}
	return snap
}

func foldOf(snap sessiondata.FoldSnapshot) sessionadapter.FoldFunc {
	return func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return snap, true
	}
}

func TestDSHAdapterImplementsThePromptCapabilities(t *testing.T) {
	caps := sessionadapter.PromptCapabilitiesOf(&Adapter{})
	if !caps.Send || !caps.SendSteer || !caps.SteerPending {
		t.Fatalf("DSH capabilities = %+v, want all three", caps)
	}
}

func TestDSHSteerPendingMapsTheFourStates(t *testing.T) {
	t.Run("next-turn is steered through updateQueue", func(t *testing.T) {
		transport := &promptTransport{}
		a := sendAdapter(t, transport)
		a.SetFold(foldOf(snapshotWith(t, map[string]any{
			consumers.InboxID: consumers.InboxState{
				NextTurn: []consumers.InboxItem{{ID: "item-1", RPCID: "req-1", Text: "queued"}},
			},
		})))
		got, err := a.SteerPending(context.Background(), "s-1", "req-1")
		if err != nil {
			t.Fatalf("SteerPending: %v", err)
		}
		if got.Status != sessiondata.SteerSteered {
			t.Fatalf("steer result = %+v, want steered", got)
		}
		if transport.method != "session/updateQueue" || transport.calls != 1 {
			t.Fatalf("method=%q calls=%d", transport.method, transport.calls)
		}
		request, _ := transport.args["request"].(map[string]any)
		action, _ := request["action"].(map[string]any)
		if request["itemId"] != "item-1" || action["kind"] != "steer" {
			t.Fatalf("updateQueue request = %+v", request)
		}
	})

	t.Run("next-step is already steered", func(t *testing.T) {
		transport := &promptTransport{}
		a := sendAdapter(t, transport)
		a.SetFold(foldOf(snapshotWith(t, map[string]any{
			consumers.InboxID: consumers.InboxState{
				NextStep: []consumers.InboxItem{{ID: "item-1", RPCID: "req-1"}},
			},
		})))
		got, err := a.SteerPending(context.Background(), "s-1", "req-1")
		if err != nil {
			t.Fatalf("SteerPending: %v", err)
		}
		if got.Status != sessiondata.SteerAlreadySteered || transport.calls != 0 {
			t.Fatalf("steer result = %+v calls=%d", got, transport.calls)
		}
	})

	t.Run("claimed but uncommitted is in-progress", func(t *testing.T) {
		transport := &promptTransport{}
		a := sendAdapter(t, transport)
		a.SetFold(foldOf(snapshotWith(t, map[string]any{
			folds.SteeringID: map[string]any{"inFlightRpcIds": map[string]string{"item-1": "req-1"}},
		})))
		got, err := a.SteerPending(context.Background(), "s-1", "req-1")
		if err != nil {
			t.Fatalf("SteerPending: %v", err)
		}
		if got.Status != sessiondata.SteerInProgress || transport.calls != 0 {
			t.Fatalf("steer result = %+v calls=%d", got, transport.calls)
		}
	})

	t.Run("committed returns the row", func(t *testing.T) {
		transport := &promptTransport{}
		a := sendAdapter(t, transport)
		a.SetFold(foldOf(snapshotWith(t, map[string]any{
			folds.UserRowID: map[string]any{
				"rows": []map[string]any{{"seq": 9, "text": "hello", "requestId": "req-1"}},
			},
		})))
		got, err := a.SteerPending(context.Background(), "s-1", "req-1")
		if err != nil {
			t.Fatalf("SteerPending: %v", err)
		}
		if got.Status != sessiondata.SteerSent || got.Message == nil || got.Message.Seq != 9 {
			t.Fatalf("steer result = %+v, want the committed row", got)
		}
		if transport.calls != 0 {
			t.Fatalf("a committed steer called the daemon %d times", transport.calls)
		}
	})

	t.Run("unknown is not found", func(t *testing.T) {
		transport := &promptTransport{}
		a := sendAdapter(t, transport)
		a.SetFold(foldOf(snapshotWith(t, map[string]any{
			consumers.InboxID: consumers.InboxState{},
		})))
		if _, err := a.SteerPending(context.Background(), "s-1", "missing"); !errors.Is(err, sessiondata.ErrPendingPromptNotFound) {
			t.Fatalf("SteerPending error = %v, want ErrPendingPromptNotFound", err)
		}
	})
}

func TestDSHSendIsIdempotentForACommittedRequestID(t *testing.T) {
	transport := &promptTransport{}
	a := sendAdapter(t, transport)
	a.SetFold(foldOf(snapshotWith(t, map[string]any{
		folds.UserRowID: map[string]any{
			"rows": []map[string]any{{"seq": 4, "text": "hello", "requestId": "req-once", "time": 11}},
		},
	})))
	for _, send := range []func(context.Context, string, sessiondata.Prompt) (sessiondata.PromptReceipt, error){
		a.Send, a.SendSteer,
	} {
		receipt, err := send(context.Background(), "s-1", sessiondata.Prompt{RequestID: "req-once", Text: "hello"})
		if err != nil {
			t.Fatalf("send: %v", err)
		}
		if receipt.RequestID != "req-once" {
			t.Fatalf("receipt = %+v", receipt)
		}
	}
	if transport.calls != 0 {
		t.Fatalf("a committed request id reached the daemon %d times", transport.calls)
	}
}

func TestDSHFindCommittedPromptReadsTheUserRowRequestID(t *testing.T) {
	a := sendAdapter(t, &promptTransport{})
	a.SetFold(foldOf(snapshotWith(t, map[string]any{
		folds.UserRowID: map[string]any{
			"rows": []map[string]any{{"seq": 5, "text": "hello", "requestId": "req-9", "time": 12}},
		},
	})))
	msg, ok, err := a.FindCommittedPrompt(context.Background(), "s-1", "req-9")
	if err != nil || !ok || msg.Seq != 5 || msg.RequestID != "req-9" {
		t.Fatalf("FindCommittedPrompt = %+v %v %v", msg, ok, err)
	}
	if _, ok, _ := a.FindCommittedPrompt(context.Background(), "s-1", "other"); ok {
		t.Fatal("an unknown request id was reported committed")
	}
}
