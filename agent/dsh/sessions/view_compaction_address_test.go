package sessions

import (
	"encoding/json"
	"testing"
)

// A compaction row carries the address of the fold it stands for: a manual
// /compact names its command, an automatic checkpoint names its fold. Other
// rows carry neither, so a reader never asks for a summary of a row that is
// not a fold.
func TestProjectCompactionRowsCarryTheFoldAddress(t *testing.T) {
	got := Project([]Event{
		{Type: "command/run", Seq: 1, Time: 1, Data: json.RawMessage(`{"commandId":"c1","name":"compact","source":{"kind":"user"}}`)},
		{Type: "command/done", Seq: 2, Time: 2, Data: json.RawMessage(`{"commandId":"c1","kind":"success","text":"Compacted."}`)},
		{Type: "compaction/start", Seq: 3, Time: 3, Data: json.RawMessage(`{"compactionId":"k1","turn":1}`)},
		{Type: "compaction/summary", Seq: 4, Time: 4, Data: json.RawMessage(`{"compactionId":"k1","shadowedSeqs":[1],"shadowedTokenCount":10}`)},
		{Type: "user/message", Seq: 5, Time: 5, Data: json.RawMessage(`{"source":{"kind":"compact-checkpoint","compactionId":"k1"},"content":[]}`)},
	})
	if len(got) != 3 {
		t.Fatalf("rows = %+v", got)
	}
	pending, settled, auto := got[0], got[1], got[2]
	if pending.SourceCommandID != "c1" || pending.CompactionID != "" {
		t.Fatalf("pending address = %+v", pending)
	}
	if settled.SourceCommandID != "c1" || settled.CompactionID != "" {
		t.Fatalf("settled address = %+v", settled)
	}
	if auto.CompactionID != "k1" || auto.SourceCommandID != "" {
		t.Fatalf("automatic address = %+v", auto)
	}
}
