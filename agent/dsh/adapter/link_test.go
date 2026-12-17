package adapter

import (
	"context"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A session's page is its daemon's page with the session the page reads: the
// caller says which origin the reader reaches it on, and the token rides only
// when that origin is a private one.
func TestDSHLinkBuildsTheSessionPage(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{
		ID: "dsh", Runner: RunnerKind, Home: t.TempDir(),
		Endpoint: sessiondata.Endpoint{Origin: "http://127.0.0.1:3080", Token: "secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	link, err := a.Link(context.Background(), "s-1", sessiondata.LinkOptions{Base: "http://127.0.0.1:3080"})
	if err != nil {
		t.Fatal(err)
	}
	if link.URL != "http://127.0.0.1:3080/?session=s-1&token=secret" {
		t.Fatalf("url = %q", link.URL)
	}
	// A public origin is seen and shared: the token must not ride it.
	link, err = a.Link(context.Background(), "s-1", sessiondata.LinkOptions{Base: "https://eluc.example", OmitCredential: true})
	if err != nil {
		t.Fatal(err)
	}
	if link.URL != "https://eluc.example/?session=s-1" {
		t.Fatalf("public url = %q", link.URL)
	}
}

// An empty origin asks for a path on the page the reader is on (an embedded
// backend has no origin of its own), and a session with no id has no page.
func TestDSHLinkWithoutAnOriginIsRelative(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	link, err := a.Link(context.Background(), " s-2 ", sessiondata.LinkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if link.URL != "/?session=s-2" {
		t.Fatalf("url = %q", link.URL)
	}
	link, err = a.Link(context.Background(), "  ", sessiondata.LinkOptions{Base: "http://x"})
	if err != nil || link.URL != "" {
		t.Fatalf("empty session: url=%q err=%v", link.URL, err)
	}
}

// A caller that could not say where the reader is gets the source's own origin:
// the configured endpoint, and when that is empty the daemon's record or the
// default port.
func TestDSHLinkOwnOriginWhenTheCallerHasNone(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{
		ID: "dsh", Runner: RunnerKind, Home: t.TempDir(),
		Endpoint: sessiondata.Endpoint{Origin: "http://127.0.0.1:3999", Token: "tok"},
	})
	if err != nil {
		t.Fatal(err)
	}
	link, err := adapter.(*Adapter).Link(context.Background(), "s-1", sessiondata.LinkOptions{UseOwnOrigin: true})
	if err != nil {
		t.Fatal(err)
	}
	if link.URL != "http://127.0.0.1:3999/?session=s-1&token=tok" {
		t.Fatalf("url = %q", link.URL)
	}
}
