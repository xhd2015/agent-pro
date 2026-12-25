package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// transferAdapter implements the three optional session transfer interfaces.
type transferAdapter struct {
	fakeAdapter
	archive    sessiondata.SessionArchive
	exportErr  error
	exportedID string
	exportOpID string
	imported   sessiondata.SessionImportResult
	importErr  error
	importReq  sessiondata.SessionImportRequest
	deleted    sessiondata.SessionDeleteResult
	deleteErr  error
	deletedID  string
	deleteOpID string
}

func (a *transferAdapter) ExportSession(_ context.Context, req sessiondata.SessionExportRequest) (sessiondata.SessionArchive, error) {
	a.exportedID = req.SessionID
	a.exportOpID = req.OperationID
	return a.archive, a.exportErr
}

func (a *transferAdapter) ImportSession(_ context.Context, req sessiondata.SessionImportRequest) (sessiondata.SessionImportResult, error) {
	a.importReq = req
	return a.imported, a.importErr
}

func (a *transferAdapter) DeleteSession(_ context.Context, req sessiondata.SessionDeleteRequest) (sessiondata.SessionDeleteResult, error) {
	a.deletedID = req.SessionID
	a.deleteOpID = req.OperationID
	return a.deleted, a.deleteErr
}

type transferFactory struct{ adapter *transferAdapter }

func (f transferFactory) Kind() string { return "dsh" }
func (f transferFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.src = src
	return f.adapter, nil
}

type exportOnlyAdapter struct {
	fakeAdapter
}

func (a *exportOnlyAdapter) ExportSession(context.Context, sessiondata.SessionExportRequest) (sessiondata.SessionArchive, error) {
	return sessiondata.SessionArchive{}, nil
}

type deleteOnlyAdapter struct {
	fakeAdapter
}

func (a *deleteOnlyAdapter) DeleteSession(context.Context, sessiondata.SessionDeleteRequest) (sessiondata.SessionDeleteResult, error) {
	return sessiondata.SessionDeleteResult{}, nil
}

// declaredAdapter implements the support declaration only; it names capabilities
// whose interface methods arrive later (stage 2 declares, the next step implements).
type declaredAdapter struct {
	fakeAdapter
	caps SessionTransferCapabilities
}

func (a *declaredAdapter) SupportedSessionTransfer() SessionTransferCapabilities { return a.caps }

// declaredNarrowingAdapter implements all three interfaces but declares nothing
// for its source: the declaration is authoritative.
type declaredNarrowingAdapter struct {
	transferAdapter
	caps SessionTransferCapabilities
}

func (a *declaredNarrowingAdapter) SupportedSessionTransfer() SessionTransferCapabilities {
	return a.caps
}

func TestSessionTransferCapabilitiesOfFollowsInterfaces(t *testing.T) {
	if caps := SessionTransferCapabilitiesOf(&fakeAdapter{}); caps != (SessionTransferCapabilities{}) {
		t.Fatalf("plain adapter caps = %+v, want none", caps)
	}
	if caps := SessionTransferCapabilitiesOf(&exportOnlyAdapter{}); !caps.Export || caps.Import || caps.Delete {
		t.Fatalf("export-only caps = %+v", caps)
	}
	if caps := SessionTransferCapabilitiesOf(&deleteOnlyAdapter{}); !caps.Delete || caps.Export || caps.Import {
		t.Fatalf("delete-only caps = %+v", caps)
	}
	if caps := SessionTransferCapabilitiesOf(&transferAdapter{}); !caps.Export || !caps.Import || !caps.Delete {
		t.Fatalf("full adapter caps = %+v", caps)
	}
}

func TestSessionTransferCapabilitiesSupportDeclarationIsAuthoritative(t *testing.T) {
	// A declaration can name an operation whose method has not landed yet: the
	// dsh/dsh-go adapter shares one implementation and only the source knows.
	declared := &declaredAdapter{caps: SessionTransferCapabilities{Export: true, Import: true, Delete: true}}
	if caps := SessionTransferCapabilitiesOf(declared); !caps.Export || !caps.Import || !caps.Delete {
		t.Fatalf("declared caps = %+v, want all three", caps)
	}
	// An adapter that implements the interfaces but declares nothing for its
	// source (the Node dsh source of the shared adapter) answers the declaration.
	narrowed := &declaredNarrowingAdapter{caps: SessionTransferCapabilities{}}
	if caps := SessionTransferCapabilitiesOf(narrowed); caps != (SessionTransferCapabilities{}) {
		t.Fatalf("narrowed caps = %+v, want none", caps)
	}
	narrowed.caps = SessionTransferCapabilities{Export: true}
	if caps := SessionTransferCapabilitiesOf(narrowed); !caps.Export || caps.Import || caps.Delete {
		t.Fatalf("narrowed caps = %+v, want export only", caps)
	}
}

// routedTransferFactory serves two dsh-kind sources with different adapters,
// the way one kind's factory opens a dsh and a dsh-go source differently.
type routedTransferFactory struct{ bySource map[string]Adapter }

func (f routedTransferFactory) Kind() string { return "dsh" }

func (f routedTransferFactory) Open(src sessiondata.Source) (Adapter, error) {
	adapter := f.bySource[src.ID]
	switch a := adapter.(type) {
	case *transferAdapter:
		a.src = src
	case *fakeAdapter:
		a.src = src
	}
	return adapter, nil
}

func TestRegistrySessionTransferRefusesUnsupportedSources(t *testing.T) {
	adapter := &transferAdapter{}
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"},
			{ID: "dsh", Runner: "dsh", Home: "/w/dsh"},
		},
		Factories: []Factory{routedTransferFactory{bySource: map[string]Adapter{
			"dsh-go": adapter,
			"dsh":    &fakeAdapter{},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The dsh source's adapter (fakeAdapter) implements nothing.
	if _, err := registry.ExportSession(context.Background(), "dsh", sessiondata.SessionExportRequest{SessionID: "session-a"}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("export unsupported = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.ImportSession(context.Background(), "dsh", sessiondata.SessionImportRequest{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("import unsupported = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.DeleteSession(context.Background(), "dsh", sessiondata.SessionDeleteRequest{SessionID: "session-a"}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("delete unsupported = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.ExportSession(context.Background(), "missing", sessiondata.SessionExportRequest{SessionID: "session-a"}); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("export unknown = %v, want ErrUnknownSource", err)
	}
	if caps := registry.SessionTransferCapabilities("dsh"); caps != (SessionTransferCapabilities{}) {
		t.Fatalf("dsh caps = %+v, want none", caps)
	}
	if caps := registry.SessionTransferCapabilities("dsh-go"); !caps.Export || !caps.Import || !caps.Delete {
		t.Fatalf("dsh-go caps = %+v, want all three", caps)
	}
	if caps := registry.SessionTransferCapabilities("missing"); caps != (SessionTransferCapabilities{}) {
		t.Fatalf("unknown caps = %+v, want none", caps)
	}
}

func TestRegistryExportSessionCarriesAndValidatesTheArchive(t *testing.T) {
	data := []byte("archive-bytes")
	adapter := &transferAdapter{archive: sessiondata.NewSessionArchive("session-a", "/tmp/work", data)}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"}},
		Factories: []Factory{transferFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := registry.ExportSession(context.Background(), "dsh-go", sessiondata.SessionExportRequest{SessionID: " session-a ", OperationID: " op-1 "})
	if err != nil {
		t.Fatalf("ExportSession: %v", err)
	}
	if adapter.exportedID != "session-a" || adapter.exportOpID != "op-1" {
		t.Fatalf("adapter got session id %q / operation %q", adapter.exportedID, adapter.exportOpID)
	}
	if err := archive.Validate(); err != nil || string(archive.Data) != string(data) {
		t.Fatalf("archive = %+v, %v", archive, err)
	}
	if _, err := registry.ExportSession(context.Background(), "dsh-go", sessiondata.SessionExportRequest{SessionID: "  "}); err == nil {
		t.Fatal("export without a session id accepted")
	}
	// An adapter returning a descriptor that disagrees with its bytes is refused.
	adapter.archive.Size++
	if _, err := registry.ExportSession(context.Background(), "dsh-go", sessiondata.SessionExportRequest{SessionID: "session-a"}); !errors.Is(err, sessiondata.ErrSessionArchiveInvalid) {
		t.Fatalf("invalid archive = %v, want ErrSessionArchiveInvalid", err)
	}
}

func TestRegistryImportSessionValidatesTheRequest(t *testing.T) {
	archive := sessiondata.NewSessionArchive("session-a", "/tmp/work", []byte("archive-bytes"))
	adapter := &transferAdapter{imported: sessiondata.SessionImportResult{SessionID: "session-new", Cwd: "/tmp/target"}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"}},
		Factories: []Factory{transferFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.ImportSession(context.Background(), "dsh-go", sessiondata.SessionImportRequest{
		Archive: archive, Cwd: " /tmp/target ", SessionID: " session-new ", CreateCwd: true,
	})
	if err != nil {
		t.Fatalf("ImportSession: %v", err)
	}
	if got.SessionID != "session-new" || adapter.importReq.Cwd != "/tmp/target" || adapter.importReq.SessionID != "session-new" {
		t.Fatalf("result = %+v, adapter request = %+v", got, adapter.importReq)
	}
	if !adapter.importReq.CreateCwd || string(adapter.importReq.Archive.Data) != "archive-bytes" {
		t.Fatalf("adapter request = %+v", adapter.importReq)
	}
	if _, err := registry.ImportSession(context.Background(), "dsh-go", sessiondata.SessionImportRequest{Archive: archive}); !errors.Is(err, sessiondata.ErrSessionCwdInvalid) {
		t.Fatalf("missing cwd = %v, want ErrSessionCwdInvalid", err)
	}
	bad := archive
	bad.SHA256 = "deadbeef"
	if _, err := registry.ImportSession(context.Background(), "dsh-go", sessiondata.SessionImportRequest{Archive: bad, Cwd: "/tmp/target"}); !errors.Is(err, sessiondata.ErrSessionArchiveInvalid) {
		t.Fatalf("invalid archive = %v, want ErrSessionArchiveInvalid", err)
	}
}

func TestRegistryDeleteSessionCarriesTheSession(t *testing.T) {
	adapter := &transferAdapter{deleted: sessiondata.SessionDeleteResult{SessionID: "session-a", Deleted: true}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"}},
		Factories: []Factory{transferFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.DeleteSession(context.Background(), "dsh-go", sessiondata.SessionDeleteRequest{SessionID: "session-a"})
	if err != nil || !got.Deleted || adapter.deletedID != "session-a" {
		t.Fatalf("delete = %+v, %v (adapter saw %q)", got, err, adapter.deletedID)
	}
	if _, err := registry.DeleteSession(context.Background(), "dsh-go", sessiondata.SessionDeleteRequest{SessionID: ""}); err == nil {
		t.Fatal("delete without a session id accepted")
	}
}

// progressAdapter implements the optional progress reader over a fixed answer.
type progressAdapter struct {
	fakeAdapter
	progress sessiondata.SessionTransferProgress
	found    bool
	err      error
	opID     string
}

func (a *progressAdapter) SessionTransferProgress(_ context.Context, operationID string) (sessiondata.SessionTransferProgress, bool, error) {
	a.opID = operationID
	return a.progress, a.found, a.err
}

type progressFactory struct{ adapter *progressAdapter }

func (f progressFactory) Kind() string { return "dsh" }
func (f progressFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.src = src
	return f.adapter, nil
}

func TestRegistrySessionTransferProgressReadsTheRecordedOperation(t *testing.T) {
	want := sessiondata.SessionTransferProgress{
		OperationID: "op-1", SourceID: "dsh-go", Kind: sessiondata.SessionTransferImport,
		State: sessiondata.SessionTransferSucceeded, Phase: sessiondata.SessionTransferSettled,
		SessionID: "session-new", BytesDone: 12, BytesTotal: 12,
	}
	adapter := &progressAdapter{progress: want, found: true}
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"},
			{ID: "codex", Runner: "codex"},
		},
		Factories: []Factory{progressFactory{adapter: adapter}, &fakeFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := registry.SessionTransferProgress(context.Background(), "dsh-go", " op-1 ")
	if err != nil || !found || got != want {
		t.Fatalf("progress = %+v, %v, %v", got, found, err)
	}
	if adapter.opID != "op-1" {
		t.Fatalf("adapter got operation id %q", adapter.opID)
	}
	// No record for the operation is found=false with no error.
	adapter.found = false
	if _, found, err := registry.SessionTransferProgress(context.Background(), "dsh-go", "op-missing"); err != nil || found {
		t.Fatalf("missing progress = found=%v err=%v", found, err)
	}
	// An adapter that records no progress has no capability for the door.
	if _, _, err := registry.SessionTransferProgress(context.Background(), "codex", "op-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("no progress reader = %v, want ErrUnsupportedRunner", err)
	}
	if _, _, err := registry.SessionTransferProgress(context.Background(), "missing", "op-1"); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("unknown source = %v, want ErrUnknownSource", err)
	}
	if _, _, err := registry.SessionTransferProgress(context.Background(), "dsh-go", "  "); err == nil {
		t.Fatal("progress without an operation id accepted")
	}
}
