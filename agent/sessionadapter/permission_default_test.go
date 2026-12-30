package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Fake adapters prove the registry contract and the two capability bits, not
// any runner's own storage: one adapter per capability combination.

type permissionDefaultReaderAdapter struct {
	plainAdapter
	read   sessiondata.PermissionDefaultRead
	err    error
	called bool
}

func (a *permissionDefaultReaderAdapter) PermissionDefault(context.Context) (sessiondata.PermissionDefaultRead, error) {
	a.called = true
	return a.read, a.err
}

type permissionDefaultWriterAdapter struct {
	plainAdapter
	gotPreset string
	gotOpts   sessiondata.PermissionOptions
	accepted  string
	err       error
	called    bool
}

func (a *permissionDefaultWriterAdapter) SetPermissionDefault(_ context.Context, preset string, opts sessiondata.PermissionOptions) (string, error) {
	a.called = true
	a.gotPreset = preset
	a.gotOpts = opts
	return a.accepted, a.err
}

type permissionDefaultBothAdapter struct {
	plainAdapter
	current  string
	accepted string
}

func (a *permissionDefaultBothAdapter) PermissionDefault(context.Context) (sessiondata.PermissionDefaultRead, error) {
	return sessiondata.PermissionDefaultRead{
		Facts: sessiondata.PermissionDefaultFacts{
			Current:  a.current,
			Options:  []sessiondata.PermissionOption{{Value: "read-only", Name: "read-only"}},
			Writable: true,
		},
	}, nil
}

func (a *permissionDefaultBothAdapter) SetPermissionDefault(_ context.Context, preset string, _ sessiondata.PermissionOptions) (string, error) {
	a.current = preset
	return preset, nil
}

type permissionDefaultSupportAdapter struct {
	permissionDefaultBothAdapter
	declared PermissionCapabilities
}

func (a *permissionDefaultSupportAdapter) SupportedPermission() PermissionCapabilities {
	return a.declared
}

func newPermissionDefaultRegistry(t *testing.T) (*Registry, map[string]Adapter) {
	t.Helper()
	read := &permissionDefaultReaderAdapter{
		plainAdapter: plainAdapter{src: sessiondata.Source{ID: "read", Runner: "dsh"}},
		read: sessiondata.PermissionDefaultRead{
			Facts: sessiondata.PermissionDefaultFacts{
				Current:  "workspace-write",
				Options:  []sessiondata.PermissionOption{{Value: "read-only", Name: "read-only"}},
				Writable: false,
			},
		},
	}
	write := &permissionDefaultWriterAdapter{
		plainAdapter: plainAdapter{src: sessiondata.Source{ID: "write", Runner: "dsh"}},
		accepted:     "danger-full-access",
	}
	both := &permissionDefaultBothAdapter{
		plainAdapter: plainAdapter{src: sessiondata.Source{ID: "both", Runner: "dsh"}},
		current:      "workspace-write",
	}
	plain := &plainAdapter{src: sessiondata.Source{ID: "plain", Runner: "dsh"}}
	adapters := map[string]Adapter{
		"read":  read,
		"write": write,
		"both":  both,
		"plain": plain,
	}
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "read", Runner: "dsh"},
			{ID: "write", Runner: "dsh"},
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

// The default's read and write are two capabilities of their own: neither
// implies the other, and neither says anything about a session's own gear.
func TestPermissionDefaultCapabilitiesAreIndependentBits(t *testing.T) {
	_, adapters := newPermissionDefaultRegistry(t)
	for _, tc := range []struct {
		sourceID     string
		defaultRead  bool
		defaultWrite bool
	}{
		{sourceID: "read", defaultRead: true},
		{sourceID: "write", defaultWrite: true},
		{sourceID: "both", defaultRead: true, defaultWrite: true},
		{sourceID: "plain"},
	} {
		got := PermissionCapabilitiesOf(adapters[tc.sourceID])
		if got.DefaultRead != tc.defaultRead || got.DefaultWrite != tc.defaultWrite {
			t.Fatalf("%s: default caps = %+v, want read=%v write=%v", tc.sourceID, got, tc.defaultRead, tc.defaultWrite)
		}
		// None of these adapters answers a session's gear, so the session bits
		// must stay false: the default must not leak into them.
		if got.Read || got.Write {
			t.Fatalf("%s: session gear caps = %+v, want false", tc.sourceID, got)
		}
	}
}

// A per-source declaration narrows the default bits the same way it narrows the
// session bits: one adapter serving two deployments declares what its own
// source has.
func TestPermissionDefaultCapabilitiesNarrowedBySupport(t *testing.T) {
	narrowed := &permissionDefaultSupportAdapter{
		permissionDefaultBothAdapter: permissionDefaultBothAdapter{current: "workspace-write"},
		declared:                     PermissionCapabilities{DefaultRead: true},
	}
	got := PermissionCapabilitiesOf(narrowed)
	if !got.DefaultRead || got.DefaultWrite {
		t.Fatalf("narrowed caps = %+v, want only the read", got)
	}

	full := &permissionDefaultSupportAdapter{
		permissionDefaultBothAdapter: permissionDefaultBothAdapter{current: "workspace-write"},
		declared:                     PermissionCapabilities{DefaultRead: true, DefaultWrite: true, WhileRunning: sessiondata.PermissionChangeImmediate},
	}
	got = PermissionCapabilitiesOf(full)
	if !got.DefaultRead || !got.DefaultWrite {
		t.Fatalf("full caps = %+v", got)
	}
	// WhileRunning is the session write's answer; a default declaration must
	// not attach one to a runner that cannot change a session's gear.
	if got.Read || got.Write || got.WhileRunning != "" {
		t.Fatalf("session bits after a default-only declaration = %+v", got)
	}
}

// The read door answers through the adapter bound to the source, and refuses a
// runner that cannot read a default rather than answering an empty one.
func TestRegistryPermissionDefaultReadsThroughAdapter(t *testing.T) {
	registry, adapters := newPermissionDefaultRegistry(t)
	read := adapters["read"].(*permissionDefaultReaderAdapter)

	got, err := registry.PermissionDefault(context.Background(), "read")
	if err != nil {
		t.Fatalf("PermissionDefault: %v", err)
	}
	if !read.called {
		t.Fatal("the adapter was not asked")
	}
	if got.Facts.Current != "workspace-write" || len(got.Facts.Options) != 1 || got.Facts.Writable {
		t.Fatalf("facts = %+v", got.Facts)
	}
	if _, err := registry.PermissionDefault(context.Background(), "write"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("read on a write-only runner = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.PermissionDefault(context.Background(), "plain"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("read on a plain runner = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.PermissionDefault(context.Background(), "nobody"); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("read on an unknown source = %v, want ErrUnknownSource", err)
	}
}

// The write door forwards the preset and the neutral options, answers the
// runner's own accepted value, and keeps every refusal the adapter states.
func TestRegistrySetPermissionDefaultForwardsPresetAndOptions(t *testing.T) {
	registry, adapters := newPermissionDefaultRegistry(t)
	write := adapters["write"].(*permissionDefaultWriterAdapter)

	accepted, err := registry.SetPermissionDefault(context.Background(), "write", "  danger-full-access  ",
		sessiondata.PermissionOptions{AllowServiceStart: true})
	if err != nil {
		t.Fatalf("SetPermissionDefault: %v", err)
	}
	if !write.called || write.gotPreset != "danger-full-access" || !write.gotOpts.AllowServiceStart {
		t.Fatalf("adapter saw preset=%q opts=%+v", write.gotPreset, write.gotOpts)
	}
	if accepted != "danger-full-access" {
		t.Fatalf("accepted = %q, want the runner's own answer", accepted)
	}

	// An empty preset is a malformed request, refused before the adapter.
	write.called = false
	if _, err := registry.SetPermissionDefault(context.Background(), "write", "   ", sessiondata.PermissionOptions{}); err == nil {
		t.Fatal("SetPermissionDefault accepted an empty preset")
	}
	if write.called {
		t.Fatal("an empty preset reached the adapter")
	}

	// A runner with no writer is unsupported, not a failed write.
	if _, err := registry.SetPermissionDefault(context.Background(), "read", "read-only", sessiondata.PermissionOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("write on a read-only runner = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.SetPermissionDefault(context.Background(), "nobody", "read-only", sessiondata.PermissionOptions{}); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("write on an unknown source = %v, want ErrUnknownSource", err)
	}
}

// The adapter's refusals travel unchanged: a caller classifies on the neutral
// error, and never on a sentence it would have to parse.
func TestRegistrySetPermissionDefaultPropagatesRefusal(t *testing.T) {
	registry, adapters := newPermissionDefaultRegistry(t)
	write := adapters["write"].(*permissionDefaultWriterAdapter)

	for _, want := range []error{sessiondata.ErrPermissionPresetUnknown, sessiondata.ErrPermissionUnavailable} {
		write.err = want
		_, err := registry.SetPermissionDefault(context.Background(), "write", "read-only", sessiondata.PermissionOptions{})
		if !errors.Is(err, want) {
			t.Fatalf("error = %v, want %v", err, want)
		}
	}
	write.err = nil
}

// The read door hands back the reader's own refusal too: a deployment whose
// default cannot be read is a failure to state, not an empty default.
func TestRegistryPermissionDefaultPropagatesReadRefusal(t *testing.T) {
	registry, adapters := newPermissionDefaultRegistry(t)
	read := adapters["read"].(*permissionDefaultReaderAdapter)
	read.err = sessiondata.ErrPermissionUnavailable
	if _, err := registry.PermissionDefault(context.Background(), "read"); !errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("read error = %v, want ErrPermissionUnavailable", err)
	}
}
