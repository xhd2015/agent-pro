package consumers

import (
	"slices"
	"testing"
)

func TestInboxFollowsSplicesAcrossBatches(t *testing.T) {
	f := newFixture(t)
	const id = "s-inbox"
	path := f.plain(id, headerAt(id, 3)+
		row("agent/inbox/spliced", 0, `{"target":"next-turn","start":0,"inserted":[{"id":"a","content":[{"type":"text","text":" A"}]},{"id":"b","content":[{"type":"text","text":"B"}]}]}`)+
		row("agent/inbox/spliced", 1, `{"target":"next-step","start":0,"inserted":[{"id":"step","content":[{"type":"text","text":"Steered"}]}]}`))
	bus := f.bus(Options{Consumers: []Consumer{Inbox()}})
	var inbox InboxState
	if !mustSync(t, bus, id).Value(InboxID, &inbox) || inbox.Invalid ||
		!slices.Equal(inbox.NextTurn, []InboxItem{{ID: "a", Text: "A"}, {ID: "b", Text: "B"}}) ||
		!slices.Equal(inbox.NextStep, []InboxItem{{ID: "step", Text: "Steered"}}) {
		t.Fatalf("initial inbox = %+v", inbox)
	}

	appendBytes(t, path, []byte(
		row("agent/inbox/spliced", 2, `{"target":"next-turn","start":0,"removedCount":1,"inserted":[]}`)+
			row("turn/end", 3, `{"reason":{"kind":"interrupted"}}`)+
			row("agent/inbox/spliced", 4, `{"target":"next-turn","start":0,"inserted":[{"id":"a","content":[{"type":"image","data":"ignored"},{"type":"file","data":"ignored"}],"source":{"rpcId":"r1"}}]}`)+
			row("agent/inbox/spliced", 5, `{"target":"next-turn","start":1,"removedCount":1,"outcome":"canceled","inserted":[{"id":"b","content":[{"type":"text","text":"B edited"}]}]}`)+
			row("agent/inbox/spliced", 6, `{"target":"next-step","start":0,"removedCount":1,"outcome":"canceled","inserted":[]}`),
	))
	bus = f.bus(Options{Consumers: []Consumer{Inbox()}})
	snapshot := mustSync(t, bus, id)
	want := []InboxItem{{ID: "a", Images: 1, Files: 1, RPCID: "r1"}, {ID: "b", Text: "B edited"}}
	inbox = InboxState{}
	if snapshot.ReadBytes == 0 || snapshot.ReadBytes >= snapshot.Size ||
		!snapshot.Value(InboxID, &inbox) || inbox.Invalid || !slices.Equal(inbox.NextTurn, want) || len(inbox.NextStep) != 0 {
		t.Fatalf("appended read = %d/%d bytes, inbox = %+v", snapshot.ReadBytes, snapshot.Size, inbox)
	}
}

func TestInvalidInboxSpliceLeavesOtherFoldsAvailable(t *testing.T) {
	f := newFixture(t)
	const id = "s-invalid-inbox"
	f.plain(id, headerAt(id, 3)+
		row("agent/inbox/spliced", 0, `{"target":"next-turn","start":1,"inserted":[]}`)+
		row("session/title", 1, `{"title":"Available title","source":{"kind":"user"}}`))
	bus := f.bus(Options{Consumers: []Consumer{Inbox(), Title()}})
	snapshot := mustSync(t, bus, id)
	var inbox InboxState
	if !snapshot.Fresh || snapshot.Title() != "Available title" || !snapshot.Value(InboxID, &inbox) || !inbox.Invalid {
		t.Fatalf("snapshot title = %q, fresh = %t, inbox = %+v", snapshot.Title(), snapshot.Fresh, inbox)
	}
}
