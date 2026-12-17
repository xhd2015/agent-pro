package adapter

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestDSHAdapterDescribeAndTurnsAndSearch(t *testing.T) {
	home := t.TempDir()
	const id = "s-info-search"
	path := writeDSHLogForTranscript(t, home, id,
		`{"type":"turn/start","seq":0,"time":1000,"data":{"turn":1}}`,
		`{"type":"user/message","seq":1,"time":1001,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"alpha 统一架构"}]}}`,
		`{"type":"assistant/message","seq":2,"time":1002,"data":{"turn":1,"step":1,"message":{"role":"assistant","content":[{"type":"text","text":"beta"}]}}}`,
		`{"type":"tool/call","seq":3,"time":1003,"data":{"tool":"bash","arguments":"{\"command\":\"echo secret\"}"}}`,
		`{"type":"turn/end","seq":4,"time":1004,"data":{"turn":1,"reason":{"kind":"completed"}}}`,
		`{"type":"turn/start","seq":5,"time":2000,"data":{"turn":2}}`,
		`{"type":"user/message","seq":6,"time":2001,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"second"}]}}`,
		`{"type":"turn/end","seq":7,"time":2002,"data":{"turn":2,"reason":{"kind":"aborted"}}}`,
	)
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}

	desc, err := a.(sessionadapter.SessionDescriber).Describe(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if desc.EventsFile != path || desc.Format != sessiondata.FormatJSONL || desc.FormatVersion != 4 {
		t.Fatalf("describe=%+v want path=%q", desc, path)
	}
	if desc.SessionDir != filepath.Dir(path) {
		t.Fatalf("dir=%q want %q", desc.SessionDir, filepath.Dir(path))
	}

	page, err := a.(sessionadapter.TurnReader).Turns(context.Background(), id, sessiondata.TurnQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Turns) != 2 || page.Turns[0].Ordinal != 2 || page.Turns[0].Outcome != "aborted" || page.Turns[1].Outcome != "completed" {
		t.Fatalf("turns=%+v", page.Turns)
	}

	result, err := a.(sessionadapter.TranscriptSearcher).Search(context.Background(), id, sessiondata.SearchQuery{Pattern: "统一架构", Max: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Hits) != 1 || result.Hits[0].Seq != 1 || result.Hits[0].Turn != 1 || result.Hits[0].Kind != "user" {
		t.Fatalf("search=%+v", result)
	}
	noTool, err := a.(sessionadapter.TranscriptSearcher).Search(context.Background(), id, sessiondata.SearchQuery{Pattern: "secret", Kinds: []string{"user", "assistant"}, Max: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(noTool.Hits) != 0 {
		t.Fatalf("tool noise leaked into default search: %+v", noTool.Hits)
	}
}
