package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The permission tests use fake adapters on purpose: what is proved here is the
// registry contract and its capability derivation, not a runner's own storage.

type permissionReaderAdapter struct {
	plainAdapter
	gotSessionID string
	read         sessiondata.PermissionRead
	err          error
}

func (a *permissionReaderAdapter) Permission(_ context.Context, sessionID string) (sessiondata.PermissionRead, error) {
	a.gotSessionID = sessionID
	return a.read, a.err
}

type permissionWriterAdapter struct {
	plainAdapter
	gotSessionID string
	gotPreset    string
	gotOpts      sessiondata.PermissionOptions
	current      string
	err          error
	called       bool
}

func (a *permissionWriterAdapter) SetPermission(_ context.Context, sessionID, preset string, opts sessiondata.PermissionOptions) (string, error) {
	a.called = true
	a.gotSessionID = sessionID
	a.gotPreset = preset
	a.gotOpts = opts
	return a.current, a.err
}

type permissionBothAdapter struct {
	plainAdapter
	current string
}

func (a *permissionBothAdapter) Permission(context.Context, string) (sessiondata.PermissionRead, error) {
	return sessiondata.PermissionRead{
		Facts: sessiondata.PermissionFacts{Current: a.current, Recorded: true},
	}, nil
}

func (a *permissionBothAdapter) SetPermission(_ context.Context, _ string, preset string, _ sessiondata.PermissionOptions) (string, error) {
	a.current = preset
	return preset, nil
}

type permissionSupportAdapter struct {
	permissionBothAdapter
	declared PermissionCapabilities
}

func (a *permissionSupportAdapter) SupportedPermission() PermissionCapabilities { return a.declared }

type permissionSupportReaderAdapter struct {
	permissionReaderAdapter
	declared PermissionCapabilities
}

func (a *permissionSupportReaderAdapter) SupportedPermission() PermissionCapabilities {
	return a.declared
}

type permissionFactory struct {
	answer map[string]Adapter
}

func (f permissionFactory) Kind() string { return "dsh" }

func (f permissionFactory) Open(src sessiondata.Source) (Adapter, error) {
	if adapter, ok := f.answer[src.ID]; ok {
		return adapter, nil
	}
	return &plainAdapter{src: src}, nil
}

func newPermissionRegistry(t *testing.T) (*Registry, map[string]Adapter) {
	t.Helper()
	reader := &permissionReaderAdapter{
		plainAdapter: plainAdapter{src: sessiondata.Source{ID: "reader", Runner: "dsh"}},
		read: sessiondata.PermissionRead{
			Facts: sessiondata.PermissionFacts{
				Current:  "workspace-write",
				Recorded: true,
				Options: []sessiondata.PermissionOption{
					{Value: "read-only", Name: "read-only"},
					{Value: "workspace-write", Name: "workspace-write"},
				},
			},
			Pending: true,
		},
	}
	writer := &permissionWriterAdapter{
		plainAdapter: plainAdapter{src: sessiondata.Source{ID: "writer", Runner: "dsh"}},
		current:      "workspace-write",
	}
	both := &permissionBothAdapter{
		plainAdapter: plainAdapter{src: sessiondata.Source{ID: "both", Runner: "dsh"}},
		current:      "read-only",
	}
	plain := &plainAdapter{src: sessiondata.Source{ID: "plain", Runner: "dsh"}}
	adapters := map[string]Adapter{
		"reader": reader,
		"writer": writer,
		"both":   both,
		"plain":  plain,
	}
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "reader", Runner: "dsh"},
			{ID: "writer", Runner: "dsh"},
			{ID: "both", Runner: "dsh"},
			{ID: "plain", Runner: "dsh"},
		},
		Factories:      []Factory{permissionFactory{answer: adapters}},
		PromptQueueDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return registry, adapters
}

func TestPermissionCapabilitiesOfAdapters(t *testing.T) {
	_, adapters := newPermissionRegistry(t)
	for _, tc := range []struct {
		sourceID string
		read     bool
		write    bool
	}{
		{sourceID: "reader", read: true},
		{sourceID: "writer", write: true},
		{sourceID: "both", read: true, write: true},
		{sourceID: "plain"},
	} {
		got := PermissionCapabilitiesOf(adapters[tc.sourceID])
		if got.Read != tc.read || got.Write != tc.write {
			t.Fatalf("%s: caps = %+v, want read=%v write=%v", tc.sourceID, got, tc.read, tc.write)
		}
	}
}

// WhileRunning is the adapter's per-source declaration, not an interface it
// either implements or does not: one adapter serves two backends whose answer
// differs, and an adapter with no declaration refuses a mid-turn write.
func TestPermissionCapabilitiesWhileRunningComesFromSourceSupport(t *testing.T) {
	immediate := &permissionSupportAdapter{
		declared: PermissionCapabilities{Read: true, Write: true, WhileRunning: sessiondata.PermissionChangeImmediate},
	}
	if got := PermissionCapabilitiesOf(immediate); !got.Read || !got.Write || got.WhileRunning != sessiondata.PermissionChangeImmediate {
		t.Fatalf("immediate caps = %+v", got)
	}

	nextTurn := &permissionSupportAdapter{
		declared: PermissionCapabilities{Read: true, Write: true, WhileRunning: sessiondata.PermissionChangeNextTurn},
	}
	if got := PermissionCapabilitiesOf(nextTurn); got.WhileRunning != sessiondata.PermissionChangeNextTurn {
		t.Fatalf("next-turn caps = %+v", got)
	}

	// An adapter that does not implement PermissionSupport declares nothing: a
	// mid-turn write is refused, which is the zero value.
	plain := &permissionBothAdapter{}
	if got := PermissionCapabilitiesOf(plain); got.WhileRunning != "" {
		t.Fatalf("undeclared caps = %+v", got)
	}

	// A declaration cannot attach an effect to an adapter that cannot write.
	readOnly := &permissionSupportReaderAdapter{
		declared: PermissionCapabilities{Read: true, Write: true, WhileRunning: sessiondata.PermissionChangeImmediate},
	}
	if got := PermissionCapabilitiesOf(readOnly); !got.Read || got.Write || got.WhileRunning != "" {
		t.Fatalf("read-only caps = %+v", got)
	}
}

func TestRegistryPermissionReadsThroughAdapter(t *testing.T) {
	registry, adapters := newPermissionRegistry(t)
	reader := adapters["reader"].(*permissionReaderAdapter)

	got, err := registry.Permission(context.Background(), "reader", " s-1 ")
	if err != nil {
		t.Fatalf("permission: %v", err)
	}
	// The registry owns the address: the adapter sees the trimmed session id,
	// and the read result (including Pending) travels back unchanged.
	if reader.gotSessionID != "s-1" {
		t.Fatalf("adapter got session %q, want s-1", reader.gotSessionID)
	}
	if got.Facts.Current != "workspace-write" || !got.Facts.Recorded || !got.Pending {
		t.Fatalf("read = %+v", got)
	}
	if len(got.Facts.Options) != 2 {
		t.Fatalf("options = %+v", got.Facts.Options)
	}
}

func TestRegistryPermissionReadPropagatesRefusal(t *testing.T) {
	registry, adapters := newPermissionRegistry(t)
	reader := adapters["reader"].(*permissionReaderAdapter)
	reader.err = errors.New("backend down")

	if _, err := registry.Permission(context.Background(), "reader", "s-1"); err == nil || !errors.Is(err, reader.err) {
		t.Fatalf("err = %v, want the adapter's refusal", err)
	}
}

func TestRegistrySetPermissionPassesOptionsAndReturnsAcceptedValue(t *testing.T) {
	registry, adapters := newPermissionRegistry(t)
	writer := adapters["writer"].(*permissionWriterAdapter)

	got, err := registry.SetPermission(context.Background(), "writer", " s-2 ", " workspace-write ",
		sessiondata.PermissionOptions{AllowServiceStart: true})
	if err != nil {
		t.Fatalf("set permission: %v", err)
	}
	if !writer.called {
		t.Fatal("the writer was not called")
	}
	if writer.gotSessionID != "s-2" || writer.gotPreset != "workspace-write" {
		t.Fatalf("adapter got session=%q preset=%q", writer.gotSessionID, writer.gotPreset)
	}
	if !writer.gotOpts.AllowServiceStart {
		t.Fatalf("options did not travel: %+v", writer.gotOpts)
	}
	if got != "workspace-write" {
		t.Fatalf("accepted value = %q", got)
	}
}

func TestRegistrySetPermissionPropagatesRefusal(t *testing.T) {
	registry, adapters := newPermissionRegistry(t)
	writer := adapters["writer"].(*permissionWriterAdapter)
	writer.err = sessiondata.ErrPermissionPresetUnknown

	_, err := registry.SetPermission(context.Background(), "writer", "s-1", "turbo", sessiondata.PermissionOptions{})
	if !errors.Is(err, sessiondata.ErrPermissionPresetUnknown) {
		t.Fatalf("err = %v, want ErrPermissionPresetUnknown", err)
	}
}

func TestRegistryPermissionRefusesUnsupportedAndInvalidArguments(t *testing.T) {
	registry, adapters := newPermissionRegistry(t)
	reader := adapters["reader"].(*permissionReaderAdapter)
	writer := adapters["writer"].(*permissionWriterAdapter)

	if _, err := registry.Permission(context.Background(), "plain", "s-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("plain read: %v", err)
	}
	if _, err := registry.Permission(context.Background(), "writer", "s-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("writer read: %v", err)
	}
	if _, err := registry.SetPermission(context.Background(), "plain", "s-1", "read-only", sessiondata.PermissionOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("plain write: %v", err)
	}
	if _, err := registry.SetPermission(context.Background(), "reader", "s-1", "read-only", sessiondata.PermissionOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("reader write: %v", err)
	}
	if _, err := registry.Permission(context.Background(), "reader", "  "); err == nil {
		t.Fatal("accepted an empty session id for a read")
	}
	if _, err := registry.SetPermission(context.Background(), "writer", "  ", "read-only", sessiondata.PermissionOptions{}); err == nil {
		t.Fatal("accepted an empty session id for a write")
	}
	if _, err := registry.SetPermission(context.Background(), "writer", "s-1", "  ", sessiondata.PermissionOptions{}); err == nil {
		t.Fatal("accepted an empty preset")
	}
	// Neither refusal may have reached an adapter.
	if reader.gotSessionID != "" {
		t.Fatalf("invalid read reached the adapter with %q", reader.gotSessionID)
	}
	if writer.called {
		t.Fatal("an invalid write reached the adapter")
	}
	if _, err := registry.Permission(context.Background(), "missing", "s-1"); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("unknown source: %v", err)
	}
}

func TestRegistryPermissionCapabilitiesReflectInterfaces(t *testing.T) {
	registry, _ := newPermissionRegistry(t)
	got, err := registry.PermissionCapabilities("both")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Read || !got.Write {
		t.Fatalf("both caps = %+v", got)
	}
	plain, err := registry.PermissionCapabilities("plain")
	if err != nil {
		t.Fatal(err)
	}
	if plain.Read || plain.Write {
		t.Fatalf("plain caps = %+v", plain)
	}
	if _, err := registry.PermissionCapabilities("missing"); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("unknown source capabilities: %v", err)
	}
}

// The both-interface adapter is the shape a runner implements once it can
// answer a read and a change: the registry's write must make the next read
// return the accepted value, without the store coming back through a runner
// name.
func TestRegistryPermissionReadAfterWrite(t *testing.T) {
	registry, _ := newPermissionRegistry(t)
	if _, err := registry.SetPermission(context.Background(), "both", "s-1", "workspace-write", sessiondata.PermissionOptions{}); err != nil {
		t.Fatalf("set: %v", err)
	}
	got, err := registry.Permission(context.Background(), "both", "s-1")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.Facts.Current != "workspace-write" || !got.Facts.Recorded {
		t.Fatalf("read after write = %+v", got)
	}
}
