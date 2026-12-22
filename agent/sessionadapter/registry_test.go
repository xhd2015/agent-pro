package sessionadapter

import (
	"context"
	"errors"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
)

type fakeAdapter struct{ src sessiondata.Source }

func (a *fakeAdapter) Source() sessiondata.Source { return a.src }
func (a *fakeAdapter) Activity(context.Context, string) (sessionactivity.Snapshot, error) {
	return sessionactivity.Snapshot{}, nil
}

type fakeFactory struct {
	kind  string
	opens int
}

func (f *fakeFactory) Kind() string { return f.kind }
func (f *fakeFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.opens++
	return &fakeAdapter{src: src}, nil
}

// The registry resolves by agent runner id, not by runner kind: two dsh-kind
// rows (dsh and dsh-go) come back as two adapters bound to their own source.
func TestRegistryResolvesByAgentRunnerID(t *testing.T) {
	factory := &fakeFactory{kind: "dsh"}
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "dsh", Runner: "dsh"},
			{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"},
		},
		Factories: []Factory{factory},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []sessiondata.Source{
		{ID: "dsh", Runner: "dsh"},
		{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"},
	} {
		adapter, err := registry.Adapter(want.ID)
		if err != nil {
			t.Fatalf("adapter %s: %v", want.ID, err)
		}
		if got := adapter.Source(); got != want {
			t.Fatalf("adapter %s source = %+v, want %+v", want.ID, got, want)
		}
	}
	if factory.opens != 2 {
		t.Fatalf("opened %d adapters, want one per source", factory.opens)
	}
	// A cached adapter is the same instance and does not open again.
	first, _ := registry.Adapter("dsh")
	second, _ := registry.Adapter("dsh")
	if first != second {
		t.Fatal("a second lookup built a second adapter")
	}
	if factory.opens != 2 {
		t.Fatalf("a cached lookup opened again: %d opens", factory.opens)
	}
}

func TestRegistryRefusesUnknownSourceAndRunner(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "codex", Runner: "codex"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Adapter("missing"); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("unknown id: %v", err)
	}
	if _, err := registry.Adapter("codex"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("unsupported runner: %v", err)
	}
}

func TestRegistryRefusesDuplicatesAndIncompleteSources(t *testing.T) {
	if _, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}, {ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	}); err == nil {
		t.Fatal("accepted a duplicate source id")
	}
	if _, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}, &fakeFactory{kind: "dsh"}},
	}); err == nil {
		t.Fatal("accepted a duplicate factory")
	}
	if _, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	}); err == nil {
		t.Fatal("accepted a source without an id")
	}
	if _, err := New(Options{
		Sources: []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
	}); err != nil {
		t.Fatalf("a source with no factory is valid until it is resolved: %v", err)
	}
}

type wrongSourceFactory struct{ kind string }

func (f wrongSourceFactory) Kind() string { return f.kind }
func (f wrongSourceFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &fakeAdapter{src: sessiondata.Source{ID: "someone-else", Runner: src.Runner}}, nil
}

func TestRegistryRefusesAnAdapterBoundToAnotherSource(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{wrongSourceFactory{kind: "dsh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Adapter("dsh"); err == nil {
		t.Fatal("accepted an adapter that reported another source")
	}
}

type consumerFactory struct {
	kind   string
	set    []consumers.Consumer
	legacy []string
}

func (f consumerFactory) Kind() string { return f.kind }
func (f consumerFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &fakeAdapter{src: src}, nil
}
func (f consumerFactory) Consumers() []consumers.Consumer { return f.set }
func (f consumerFactory) LegacyConsumers() []string       { return f.legacy }

func TestRegistryCollectsRunnerConsumerSets(t *testing.T) {
	set := []consumers.Consumer{&consumers.Typed[struct{}]{Name: "dsh/tail", Ver: 1}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh", Home: "/tmp/x"}},
		Factories: []Factory{consumerFactory{kind: "dsh", set: set, legacy: []string{"tail"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sets := registry.ConsumerSets()
	if len(sets["dsh"]) != 1 || sets["dsh"][0].ID() != "dsh/tail" {
		t.Fatalf("sets=%+v", sets)
	}
	if legacy := registry.LegacyConsumers(); len(legacy["dsh"]) != 1 || legacy["dsh"][0] != "tail" {
		t.Fatalf("legacy=%+v", legacy)
	}
}

func TestRegistryRejectsUnnamespacedRunnerConsumer(t *testing.T) {
	_, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}},
		Factories: []Factory{consumerFactory{kind: "dsh", set: []consumers.Consumer{&consumers.Typed[struct{}]{Name: "tail", Ver: 1}}}},
	})
	if err == nil || !strings.Contains(err.Error(), "must be prefixed") {
		t.Fatalf("err=%v", err)
	}
}

// titleAdapter is the optional title-writer half, so the registry test can see
// whether Options.SetTitle reached it.
var got []string

type titleAdapter struct {
	fakeAdapter
	writer TitleWriterFunc
}

func (a *titleAdapter) SetTitleWriter(fn TitleWriterFunc) { a.writer = fn }

type titleFactory struct{ fakeFactory }

func (f *titleFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.opens++
	return &titleAdapter{fakeAdapter: fakeAdapter{src: src}}, nil
}

// The rename transport is injected, not opened: a registry told one hands it to
// every adapter that installs a title writer, and always with that adapter's own
// source.
func TestRegistryInjectsTheTitleWriter(t *testing.T) {
	factory := &titleFactory{fakeFactory: fakeFactory{kind: "dsh"}}
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "dsh", Runner: "dsh"},
			{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"},
		},
		Factories: []Factory{factory},
		SetTitle: func(_ context.Context, src sessiondata.Source, sessionID, title string) error {
			got = append(got, src.ID+"|"+sessionID+"|"+title)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := registry.Adapter("dsh-go")
	if err != nil {
		t.Fatal(err)
	}
	a, ok := adapter.(*titleAdapter)
	if !ok {
		t.Fatal("adapter is not the title adapter")
	}
	if a.writer == nil {
		t.Fatal("the registry did not install the title writer")
	}
	if err := a.writer(context.Background(), a.src, "s-1", "Name"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "dsh-go|s-1|Name" {
		t.Fatalf("writer got %v", got)
	}
	// A registry with no transport leaves the adapter without one.
	plain, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&titleFactory{fakeFactory: fakeFactory{kind: "dsh"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := plain.Adapter("dsh")
	if err != nil {
		t.Fatal(err)
	}
	if other.(*titleAdapter).writer != nil {
		t.Fatal("an unset transport was installed")
	}
}

// A runner with no application of its own implements no LinkReader; the call is
// refused as an unsupported capability rather than inventing an address.
func TestRegistryLinkRefusesARunnerWithNoApplication(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "codex", Runner: "codex"}},
		Factories: []Factory{&fakeFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Link(context.Background(), "codex", "s-1", sessiondata.LinkOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("link for a runner with no application: %v", err)
	}
}

type tuiAdapter struct {
	fakeAdapter
	attach func(ctx context.Context, sessionID string) (sessiondata.TUIAttach, error)
}

func (a *tuiAdapter) AttachTUI(ctx context.Context, sessionID string) (sessiondata.TUIAttach, error) {
	if a.attach == nil {
		return sessiondata.TUIAttach{URL: "ws://127.0.0.1:9/api/terminal?session_id=" + sessionID + "&attach_mode=web"}, nil
	}
	return a.attach(ctx, sessionID)
}

type tuiFactory struct{ fakeFactory }

func (f *tuiFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.opens++
	return &tuiAdapter{fakeAdapter: fakeAdapter{src: src}}, nil
}

// AttachTUI goes through the adapter that implements TUIAttacher and refuses a
// runner that has no TUI by capability, not by name.
func TestRegistryAttachesTUIThroughTheAdapterCapability(t *testing.T) {
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "codex", Runner: "codex"},
			{ID: "dsh", Runner: "dsh"},
		},
		Factories: []Factory{
			&tuiFactory{fakeFactory: fakeFactory{kind: "codex"}},
			&fakeFactory{kind: "dsh"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.AttachTUI(context.Background(), "codex", "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.URL, "session_id=s-1") || !strings.Contains(got.URL, "attach_mode=web") {
		t.Fatalf("attach url = %q", got.URL)
	}
	if _, err := registry.AttachTUI(context.Background(), "dsh", "s-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("attach for a runner without a TUI: %v", err)
	}
}

// A runner that cannot list its models answers an unsupported capability, not
// an empty catalog: "no models" and "cannot say" are different answers, and a
// picker drawn from the wrong one would look like an empty deployment.
func TestRegistryModelsRefusesARunnerWithNoCatalog(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "codex", Runner: "codex"}},
		Factories: []Factory{&fakeFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Models(context.Background(), "codex", ModelCatalogRequest{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("models for a runner with no catalog: %v", err)
	}
	if err := registry.SetModel(context.Background(), "codex", "s-1", sessiondata.ModelSelection{Provider: "p", Model: "m"}, sessiondata.ModelOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("set model for a runner with no selector: %v", err)
	}
}

// modelAdapter is a runner with a catalog and a selection: the two capabilities
// a model picker needs.
type modelAdapter struct {
	fakeAdapter
	refreshCalls int
	setRoute     sessiondata.ModelSelection
}

func (a *modelAdapter) Models(context.Context, ModelCatalogRequest) (sessiondata.ModelCatalog, error) {
	return sessiondata.ModelCatalog{Default: sessiondata.ModelSelection{Provider: "p", Model: "m"}}, nil
}

func (a *modelAdapter) RefreshModels(context.Context, ModelCatalogRequest) (sessiondata.ModelCatalog, error) {
	a.refreshCalls++
	return sessiondata.ModelCatalog{Default: sessiondata.ModelSelection{Provider: "p", Model: "fresh"}}, nil
}

func (a *modelAdapter) SetModel(_ context.Context, _ string, route sessiondata.ModelSelection, _ sessiondata.ModelOptions) error {
	a.setRoute = route
	return nil
}

type modelFactory struct{ fakeFactory }

func (f *modelFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &modelAdapter{fakeAdapter: fakeAdapter{src: src}}, nil
}

// The registry's model calls reach the adapter that owns the source, and a
// runner with no refresher still answers a refresh with a fresh read.
func TestRegistryRoutesModelCallsToTheAdaptersCapabilities(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&modelFactory{fakeFactory: fakeFactory{kind: "dsh"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := registry.RefreshModels(context.Background(), "dsh", ModelCatalogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Default.Model != "fresh" {
		t.Fatalf("refresh did not reach the refresher: %+v", catalog.Default)
	}
	if err := registry.SetModel(context.Background(), "dsh", "s-1", sessiondata.ModelSelection{Provider: "p", Model: "m"}, sessiondata.ModelOptions{}); err != nil {
		t.Fatal(err)
	}
	adapter, err := registry.Adapter("dsh")
	if err != nil {
		t.Fatal(err)
	}
	if got := adapter.(*modelAdapter).setRoute; got.Model != "m" || got.Provider != "p" {
		t.Fatalf("route = %+v", got)
	}
}

type llmProxyAdapter struct {
	*fakeAdapter
	support sessiondata.LLMProxySupport
}

func (a *llmProxyAdapter) LLMProxySupport() sessiondata.LLMProxySupport { return a.support }

type llmProxyFactory struct {
	fakeFactory
	support sessiondata.LLMProxySupport
}

func (f *llmProxyFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.opens++
	return &llmProxyAdapter{fakeAdapter: &fakeAdapter{src: src}, support: f.support}, nil
}

// A runner's proxy support is its adapter's answer: protocols and excluded
// provider kinds belong to the runner's wire, and a runner with no interface
// has no proxy support at all.
func TestRegistryLLMProxySupportIsTheAdaptersAnswer(t *testing.T) {
	support := sessiondata.LLMProxySupport{
		Protocols:            []string{sessiondata.ProtocolOpenAIResponses},
		ExcludeProviderKinds: []string{"codex"},
	}
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "codex", Runner: "codex", Home: "/w/codex", LLMProxy: sessiondata.LLMProxyEndpoint{BaseURL: " http://127.0.0.1:8890/v1 "}},
			{ID: "dsh", Runner: "dsh"},
		},
		Factories: []Factory{
			&llmProxyFactory{fakeFactory: fakeFactory{kind: "codex"}, support: support},
			&fakeFactory{kind: "dsh"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := registry.LLMProxySupport("codex")
	if !ok {
		t.Fatal("codex reports no LLMProxySupport")
	}
	if len(got.Protocols) != 1 || got.Protocols[0] != sessiondata.ProtocolOpenAIResponses {
		t.Fatalf("protocols = %+v", got.Protocols)
	}
	if len(got.ExcludeProviderKinds) != 1 || got.ExcludeProviderKinds[0] != "codex" {
		t.Fatalf("excluded = %+v", got.ExcludeProviderKinds)
	}
	if _, ok := registry.LLMProxySupport("dsh"); ok {
		t.Fatal("dsh answers proxy support without implementing the interface")
	}
	if _, ok := registry.LLMProxySupport("missing"); ok {
		t.Fatal("an unknown source answers proxy support")
	}
	srcs := registry.Sources()
	if srcs[0].LLMProxy.BaseURL != "http://127.0.0.1:8890/v1" {
		t.Fatalf("proxy endpoint was not normalized onto the source: %+v", srcs[0])
	}
}

// ownerAdapter answers the SessionOwner capability; the plain fakeAdapter does
// not, so the registry refuses a runner without it by capability, not by name.
type ownerAdapter struct {
	fakeAdapter
	owner  sessiondata.SessionOwner
	kill   sessiondata.OwnerKill
	called string
}

func (a *ownerAdapter) SessionOwner(context.Context, string) (sessiondata.SessionOwner, error) {
	a.called = "owner"
	return a.owner, nil
}

func (a *ownerAdapter) KillSessionOwner(context.Context, string) (sessiondata.OwnerKill, error) {
	a.called = "kill"
	return a.kill, nil
}

type ownerFactory struct{ kind string }

func (f *ownerFactory) Kind() string { return f.kind }
func (f *ownerFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &ownerAdapter{fakeAdapter: fakeAdapter{src: src}, owner: sessiondata.SessionOwner{SessionID: "s-1", Live: true, ExternalOwnerPid: 42}}, nil
}

func TestRegistryOwnerGoesThroughTheAdapterCapability(t *testing.T) {
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "codex", Runner: "codex"},
			{ID: "dsh", Runner: "dsh"},
		},
		Factories: []Factory{
			&ownerFactory{kind: "codex"},
			&fakeFactory{kind: "dsh"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.SessionOwner(context.Background(), "codex", "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Live || got.ExternalOwnerPid != 42 {
		t.Fatalf("owner = %+v", got)
	}
	if _, err := registry.KillSessionOwner(context.Background(), "codex", "s-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.SessionOwner(context.Background(), "dsh", "s-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("owner for a runner without the capability: %v", err)
	}
	if _, err := registry.KillSessionOwner(context.Background(), "dsh", "s-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("kill for a runner without the capability: %v", err)
	}
}

// hostingAdapter answers ListLiveHosting; the plain fakeAdapter does not.
type hostingAdapter struct {
	fakeAdapter
	rows []sessiondata.LiveHostingRow
	err  error
}

func (a *hostingAdapter) ListLiveHosting(context.Context) ([]sessiondata.LiveHostingRow, error) {
	return a.rows, a.err
}

type hostingFactory struct {
	kind string
	rows []sessiondata.LiveHostingRow
	err  error
}

func (f *hostingFactory) Kind() string { return f.kind }
func (f *hostingFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &hostingAdapter{fakeAdapter: fakeAdapter{src: src}, rows: f.rows, err: f.err}, nil
}

func TestRegistryLiveHostingGoesThroughTheAdapterCapability(t *testing.T) {
	rows := []sessiondata.LiveHostingRow{{SessionID: "c1", ITerm: "w=1 t=2"}}
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "codex", Runner: "codex"},
			{ID: "dsh", Runner: "dsh"},
		},
		Factories: []Factory{
			&hostingFactory{kind: "codex", rows: rows},
			&fakeFactory{kind: "dsh"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.ListLiveHosting(context.Background(), "codex")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].SessionID != "c1" || got[0].ITerm != "w=1 t=2" {
		t.Fatalf("rows = %+v", got)
	}
	if _, err := registry.ListLiveHosting(context.Background(), "dsh"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("live hosting for a runner without the capability: %v", err)
	}
}

// A proxy request a row cannot honour is refused by the capability table, before
// the adapter is asked: a shorter list would read as "this runner has no proxy
// models", which is a different answer from "this runner cannot have them".
func TestRegistryRefusesProxyModelsForARunnerThatCannotBridge(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&modelFactory{fakeFactory: fakeFactory{kind: "dsh"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Models(context.Background(), "dsh", ModelCatalogRequest{IncludeLLMProxy: true}); !errors.Is(err, sessiondata.ErrLLMProxyUnsupported) {
		t.Fatalf("proxy request for a runner with no bridge: %v", err)
	}
	if _, err := registry.RefreshModels(context.Background(), "dsh", ModelCatalogRequest{IncludeLLMProxy: true}); !errors.Is(err, sessiondata.ErrLLMProxyUnsupported) {
		t.Fatalf("proxy refresh for a runner with no bridge: %v", err)
	}
}

// proxiedModelAdapter is a catalog runner that can also be launched on the
// host's proxy models: the two capabilities a bridged row has.
type proxiedModelAdapter struct{ modelAdapter }

func (a *proxiedModelAdapter) LLMProxySupport() sessiondata.LLMProxySupport {
	return sessiondata.LLMProxySupport{Protocols: []string{sessiondata.ProtocolOpenAIResponses}}
}

type proxiedModelFactory struct{ fakeFactory }

func (f *proxiedModelFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &proxiedModelAdapter{modelAdapter: modelAdapter{fakeAdapter: fakeAdapter{src: src}}}, nil
}

// The bridge bit follows the adapter, not the kind's table row: the same runner
// kind is offered the proxy models through one adapter and refused through
// another.
func TestLLMProxyCapabilityFollowsTheAdapter(t *testing.T) {
	if LLMProxyCapabilitiesOf(&modelAdapter{}).Models {
		t.Fatal("an adapter with no LLMProxyLauncher must not report the bridge")
	}
	if !LLMProxyCapabilitiesOf(&proxiedModelAdapter{}).Models {
		t.Fatal("an adapter that declares LLMProxyLauncher must report the bridge")
	}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&proxiedModelFactory{fakeFactory: fakeFactory{kind: "dsh"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Models(context.Background(), "dsh", ModelCatalogRequest{IncludeLLMProxy: true}); err != nil {
		t.Fatalf("a bridged adapter must answer a proxy request: %v", err)
	}
}
