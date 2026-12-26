package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type sideChatAdapter struct {
	fakeAdapter
	supported     bool
	available     bool
	probeCalls    int
	forkedSession string
	forkOpts      sessiondata.SideChatForkOptions
}

func (a *sideChatAdapter) ForkSideChat(_ context.Context, sessionID string, opts sessiondata.SideChatForkOptions) (sessiondata.SideChatForkResult, error) {
	a.forkedSession = sessionID
	a.forkOpts = opts
	if !a.supported {
		return sessiondata.SideChatForkResult{}, sessiondata.ErrSideChatUnavailable
	}
	return sessiondata.SideChatForkResult{SessionID: "side-child"}, nil
}

func (a *sideChatAdapter) SupportedSideChat() bool { return a.supported }

func (a *sideChatAdapter) SideChatAvailable(context.Context) (bool, error) {
	a.probeCalls++
	return a.available, nil
}

type sideChatForkOnlyAdapter struct {
	fakeAdapter
}

func (a *sideChatForkOnlyAdapter) ForkSideChat(context.Context, string, sessiondata.SideChatForkOptions) (sessiondata.SideChatForkResult, error) {
	return sessiondata.SideChatForkResult{SessionID: "side-child"}, nil
}

type sideChatOpenFactory struct {
	kind string
	open func(sessiondata.Source) Adapter
}

func (f sideChatOpenFactory) Kind() string {
	if f.kind == "" {
		return "dsh"
	}
	return f.kind
}

func (f sideChatOpenFactory) Open(src sessiondata.Source) (Adapter, error) {
	return f.open(src), nil
}

func TestRegistrySideChatForwardsRequiredSessionAndOptions(t *testing.T) {
	ctx := context.Background()
	adapter := &sideChatAdapter{supported: true, available: true}
	registry, err := New(Options{
		Sources: []sessiondata.Source{{ID: "dsh-side", Runner: "dsh", Home: "/w/dsh", SideChat: true}},
		Factories: []Factory{sideChatOpenFactory{kind: "dsh", open: func(src sessiondata.Source) Adapter {
			adapter.src = src
			return adapter
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	result, err := registry.ForkSideChat(ctx, "dsh-side", "source-1", sessiondata.SideChatForkOptions{TitlePrefix: "Forge · Sink Skills"})
	if err != nil {
		t.Fatalf("fork side chat: %v", err)
	}
	if result.SessionID != "side-child" || adapter.forkedSession != "source-1" || adapter.forkOpts.TitlePrefix != "Forge · Sink Skills" {
		t.Fatalf("result = %+v, adapter session = %q, opts = %+v", result, adapter.forkedSession, adapter.forkOpts)
	}
	if _, err := registry.ForkSideChat(ctx, "dsh-side", "  ", sessiondata.SideChatForkOptions{}); !errors.Is(err, sessiondata.ErrSideChatSourceMissing) {
		t.Fatalf("blank session err = %v, want ErrSideChatSourceMissing", err)
	}

	available, err := registry.SideChatAvailable(ctx, "dsh-side")
	if err != nil || !available || adapter.probeCalls != 1 {
		t.Fatalf("available = %v, err = %v, probe calls = %d", available, err, adapter.probeCalls)
	}
	adapter.available = false
	if available, err := registry.SideChatAvailable(ctx, "dsh-side"); err != nil || available {
		t.Fatalf("unavailable probe = %v, err = %v", available, err)
	}
}

func TestRegistrySideChatWithoutCapability(t *testing.T) {
	ctx := context.Background()
	registry, err := New(Options{
		Sources: []sessiondata.Source{{ID: "plain", Runner: "dsh", Home: "/w/dsh"}},
		Factories: []Factory{sideChatOpenFactory{kind: "dsh", open: func(src sessiondata.Source) Adapter {
			return &plainAdapter{src: src}
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ForkSideChat(ctx, "plain", "source-1", sessiondata.SideChatForkOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("fork err = %v, want ErrUnsupportedRunner", err)
	}
	if available, err := registry.SideChatAvailable(ctx, "plain"); err != nil || available {
		t.Fatalf("available = %v, err = %v, want false, nil", available, err)
	}
}

func TestRegistrySideChatAvailableWithoutProbeUsesCapability(t *testing.T) {
	ctx := context.Background()
	registry, err := New(Options{
		Sources: []sessiondata.Source{{ID: "fork-only", Runner: "dsh", Home: "/w/dsh"}},
		Factories: []Factory{sideChatOpenFactory{kind: "dsh", open: func(src sessiondata.Source) Adapter {
			return &sideChatForkOnlyAdapter{fakeAdapter: fakeAdapter{src: src}}
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if available, err := registry.SideChatAvailable(ctx, "fork-only"); err != nil || !available {
		t.Fatalf("available = %v, err = %v, want true, nil", available, err)
	}
}

func TestSideChatCapabilitiesRespectPerSourceSupport(t *testing.T) {
	if SideChatCapabilitiesOf(nil).Fork {
		t.Fatal("nil adapter must not claim side chat")
	}
	if SideChatCapabilitiesOf(&plainAdapter{}).Fork {
		t.Fatal("an adapter without SideChatForker must not claim side chat")
	}
	if SideChatCapabilitiesOf(&sideChatForkOnlyAdapter{}).Fork == false {
		t.Fatal("an adapter implementing SideChatForker without support must claim side chat")
	}
	if !ActionsOf(&sideChatForkOnlyAdapter{}).SideChat {
		t.Fatal("ActionsOf must carry SideChat for a SideChatForker")
	}
	if !SideChatCapabilitiesOf(&sideChatAdapter{supported: true}).Fork {
		t.Fatal("a supported source must claim side chat")
	}
	if SideChatCapabilitiesOf(&sideChatAdapter{supported: false}).Fork {
		t.Fatal("an unsupported source must not claim side chat")
	}
}

func TestNormalizeSourceKeepsSideChat(t *testing.T) {
	got := NormalizeSource(sessiondata.Source{SideChat: true, SideChatBuiltin: true})
	if !got.SideChat || !got.SideChatBuiltin {
		t.Fatal("NormalizeSource dropped side chat flags")
	}
}
