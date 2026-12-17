package adapter

import (
	"context"
	"errors"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The refusals a Codex send can answer are translated into the neutral words a
// caller acts on: ownership offers a takeover, media says this session cannot
// carry a picture, and a missing session is not found.
func TestSubmitRefusalIsNeutral(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"owner elsewhere", codexsessions.ErrDeliverLiveElsewhere, sessiondata.ErrPromptOwnerElsewhere},
		{"terminal cannot take images", codexsessions.ErrDeliverImagesNeedPTYOwner, sessiondata.ErrPromptMediaUnsupported},
		{"no such session", codexsessions.ErrDeliverSessionNotFound, sessiondata.ErrPromptSessionNotFound},
	}
	for _, c := range cases {
		got := submitRefusal("s-1", c.err)
		if !errors.Is(got, c.want) {
			t.Fatalf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	// A failure the capability has no word for is not dressed up as one.
	plain := errors.New("codex TUI did not start")
	if got := submitRefusal("s-1", plain); !errors.Is(got, plain) || errors.Is(got, sessiondata.ErrPromptOwnerElsewhere) {
		t.Fatalf("plain failure = %v", got)
	}
}

// A send to a session with no home is refused before anything is dialled.
func TestSendRefusesAnEmptyAddress(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.(*Adapter).Send(context.Background(), "  ", sessiondata.Prompt{Text: "hi"}); err == nil {
		t.Fatal("a send with no session id was accepted")
	}
}

// Codex has no application of its own: the adapter answers no link, so the
// caller opens nothing and copies the session's id instead.
func TestCodexHasNoLinkReader(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adapter.(sessionadapter.LinkReader); ok {
		t.Fatal("codex answered a link capability")
	}
}
