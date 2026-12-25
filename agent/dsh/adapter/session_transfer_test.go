package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/sessionformat"
	"github.com/xhd2015/agent-pro/agent/dsh/sessionlayout"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessiontransfer"
)

// fakeTransferStore is the sessionstorage the shared transfer core runs
// against in this test: an in-memory map of complete session logs.
type fakeTransferStore struct {
	mu       sync.Mutex
	sessions map[string]fakeStoredSession
}

type fakeStoredSession struct {
	log      []byte
	encoding string
	cwd      string
}

func (s *fakeTransferStore) ReadArtifact(_ context.Context, sessionID string) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[sessionID]
	if !ok {
		return nil, "", sessiontransfer.ErrNotFound
	}
	return append([]byte(nil), session.log...), session.encoding, nil
}

func (s *fakeTransferStore) PublishSession(_ context.Context, spec sessiontransfer.PublishSpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[spec.ID]; ok {
		return sessiontransfer.ErrSessionExists
	}
	if s.sessions == nil {
		s.sessions = map[string]fakeStoredSession{}
	}
	s.sessions[spec.ID] = fakeStoredSession{log: append([]byte(nil), spec.Log...), encoding: spec.Encoding, cwd: spec.Cwd}
	return nil
}

func (s *fakeTransferStore) DeleteSession(_ context.Context, sessionID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[sessionID]; !ok {
		return false, nil
	}
	delete(s.sessions, sessionID)
	return true, nil
}

func (s *fakeTransferStore) session(sessionID string) (fakeStoredSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[sessionID]
	return session, ok
}

func seedTransferSession(t *testing.T, store *fakeTransferStore, id, cwd string) {
	t.Helper()
	headerLine, err := sessionformat.EncodeHeader(sessionformat.Header{
		Type: "session", Version: sessionlayout.FormatVersion, ID: id,
		CreatedAt: 1700000000000, Cwd: cwd, IsSeeded: true,
	})
	if err != nil {
		t.Fatalf("EncodeHeader: %v", err)
	}
	eventLine := []byte(`{"type":"turn/start","seq":0,"time":1700000000001,"data":{"turn":1}}`)
	logBytes, err := sessionformat.EncodeLogLines(headerLine, [][]byte{eventLine}, "none")
	if err != nil {
		t.Fatalf("EncodeLogLines: %v", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.sessions == nil {
		store.sessions = map[string]fakeStoredSession{}
	}
	store.sessions[id] = fakeStoredSession{log: logBytes, encoding: "none", cwd: cwd}
}

// fakeDSHGoServer is dsh-go's HTTP surface for the three file-level transfer
// methods, answered with the shared transfer core over a fake store.
type fakeDSHGoServer struct {
	mu       sync.Mutex
	store    *fakeTransferStore
	home     string
	server   *httptest.Server
	calls    []string
	requests []map[string]any
	failOnce map[string]string
	failAll  map[string]string
}

func newFakeDSHGoServer(t *testing.T, store *fakeTransferStore, home string) *fakeDSHGoServer {
	t.Helper()
	fake := &fakeDSHGoServer{store: store, home: home, failOnce: map[string]string{}, failAll: map[string]string{}}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.handle))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeDSHGoServer) handle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RPCID   string `json:"rpcId"`
		Method  string `json:"method"`
		Payload struct {
			Args struct {
				Request map[string]any `json:"request"`
			} `json:"args"`
		} `json:"payload"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if r.URL.Path != "/api/"+req.Method {
		http.Error(w, "bad path", http.StatusNotFound)
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, req.Method)
	f.requests = append(f.requests, req.Payload.Args.Request)
	code := ""
	if c, ok := f.failOnce[req.Method]; ok {
		code = c
		delete(f.failOnce, req.Method)
	} else if c, ok := f.failAll[req.Method]; ok {
		code = c
	}
	f.mu.Unlock()
	if code != "" {
		writeFakeRPCError(w, req.RPCID, req.Method, code)
		return
	}
	var value any
	var err error
	switch req.Method {
	case "session/export":
		value, err = f.exportSession(req.Payload.Args.Request)
	case "session/import":
		value, err = f.importSession(req.Payload.Args.Request)
	case "session/delete":
		value, err = f.deleteSession(req.Payload.Args.Request)
	default:
		http.Error(w, "unknown method", http.StatusNotFound)
		return
	}
	if err != nil {
		writeFakeRPCError(w, req.RPCID, req.Method, "gateway/internal")
		return
	}
	writeFakeRPCValue(w, req.RPCID, value)
}

func (f *fakeDSHGoServer) exportSession(request map[string]any) (any, error) {
	sessionID, _ := request["sessionId"].(string)
	path, _ := request["path"].(string)
	return sessiontransfer.Export(context.Background(), f.store, f.home, sessiontransfer.ExportRequest{SessionID: sessionID, Path: path})
}

func (f *fakeDSHGoServer) importSession(request map[string]any) (any, error) {
	path, _ := request["path"].(string)
	cwd, _ := request["cwd"].(string)
	sessionID, _ := request["sessionId"].(string)
	createCwd, _ := request["createCwd"].(bool)
	return sessiontransfer.Import(context.Background(), f.store, f.home, sessiontransfer.ImportRequest{
		Path: path, Cwd: cwd, SessionID: sessionID, CreateCwd: createCwd,
	})
}

func (f *fakeDSHGoServer) deleteSession(request map[string]any) (any, error) {
	sessionID, _ := request["sessionId"].(string)
	return sessiontransfer.Delete(context.Background(), f.store, sessiontransfer.DeleteRequest{SessionID: sessionID})
}

func (f *fakeDSHGoServer) callCount(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, call := range f.calls {
		if call == method {
			count++
		}
	}
	return count
}

func writeFakeRPCValue(w http.ResponseWriter, rpcID string, value any) {
	raw, _ := json.Marshal(value)
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"type":"server-response","rpcId":`+strconv.Quote(rpcID)+`,"result":{"ok":true,"value":`+string(raw)+`}}`)
}

func writeFakeRPCError(w http.ResponseWriter, rpcID, method, code string) {
	w.Header().Set("Content-Type", "application/json")
	body, _ := json.Marshal(map[string]any{
		"type":  "server-response",
		"rpcId": rpcID,
		"result": map[string]any{
			"ok":    false,
			"error": map[string]any{"code": code, "message": "fake refusal for " + method},
		},
	})
	_, _ = w.Write(body)
}

func newTransferTestAdapter(t *testing.T, server *fakeDSHGoServer, home, transferDir string, sessionTransfer bool) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{
		HTTP:        func() *http.Client { return server.server.Client() },
		TransferDir: transferDir,
	}).Open(sessiondata.Source{
		ID: "dsh-go", Runner: RunnerKind, Home: home,
		Endpoint:        sessiondata.Endpoint{Origin: server.server.URL, Token: "secret"},
		SessionTransfer: sessionTransfer,
	})
	if err != nil {
		t.Fatalf("open dsh adapter: %v", err)
	}
	return adapter.(*Adapter)
}

// The session transfer capability is per source: dsh and dsh-go share this
// adapter implementation, and only a dsh-go source declares it (the caller sets
// Source.SessionTransfer because it knows which binary a source points at).
func TestDSHSessionTransferCapabilityFollowsTheSource(t *testing.T) {
	open := func(src sessiondata.Source) *Adapter {
		t.Helper()
		adapter, err := NewFactory().Open(src)
		if err != nil {
			t.Fatal(err)
		}
		return adapter.(*Adapter)
	}

	dshGo := open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: t.TempDir(), SessionTransfer: true})
	if caps := sessionadapter.SessionTransferCapabilitiesOf(dshGo); !caps.Export || !caps.Import || !caps.Delete {
		t.Fatalf("dsh-go transfer caps = %+v, want all three", caps)
	}
	nodeDSH := open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if caps := sessionadapter.SessionTransferCapabilitiesOf(nodeDSH); caps != (sessionadapter.SessionTransferCapabilities{}) {
		t.Fatalf("node dsh transfer caps = %+v, want none", caps)
	}
}

// Export -> import -> delete through the adapter's own three methods: dsh-go's
// file-level endpoints are answered by the shared transfer core over a fake
// store, so the archive the adapter reads back is a real dsh-session-archive/v1
// container.
func TestDSHAdapterSessionTransferRoundTrip(t *testing.T) {
	home := t.TempDir()
	srcCwd := t.TempDir()
	dstCwd := t.TempDir()
	journalDir := t.TempDir()
	serverHome := t.TempDir()
	tmpRoot := t.TempDir()
	t.Setenv("TMPDIR", tmpRoot)

	store := &fakeTransferStore{}
	seedTransferSession(t, store, "session-a", srcCwd)
	server := newFakeDSHGoServer(t, store, serverHome)
	adapter := newTransferTestAdapter(t, server, home, journalDir, true)
	ctx := context.Background()

	archive, err := adapter.ExportSession(ctx, sessiondata.SessionExportRequest{SessionID: "session-a", OperationID: "op-export"})
	if err != nil {
		t.Fatalf("ExportSession: %v", err)
	}
	if archive.SessionID != "session-a" || archive.Cwd != srcCwd {
		t.Fatalf("archive = %+v", archive)
	}
	if err := archive.Validate(); err != nil {
		t.Fatalf("archive Validate: %v", err)
	}
	if !bytes.HasPrefix(archive.Data, []byte{0x1f, 0x8b}) {
		t.Fatal("archive bytes are not gzip data")
	}
	progress, found, err := adapter.SessionTransferProgress(ctx, "op-export")
	if err != nil || !found {
		t.Fatalf("export progress found=%v err=%v", found, err)
	}
	if progress.Kind != sessiondata.SessionTransferExport || progress.State != sessiondata.SessionTransferSucceeded ||
		progress.Phase != sessiondata.SessionTransferSettled || progress.Attempts != 1 ||
		progress.BytesDone != int64(len(archive.Data)) || progress.BytesTotal != int64(len(archive.Data)) {
		t.Fatalf("export progress = %+v", progress)
	}

	imported, err := adapter.ImportSession(ctx, sessiondata.SessionImportRequest{
		Archive: archive, Cwd: dstCwd, OperationID: "op-import",
	})
	if err != nil {
		t.Fatalf("ImportSession: %v", err)
	}
	if imported.SessionID == "" || !strings.HasPrefix(imported.SessionID, sessionlayout.SessionPrefix) {
		t.Fatalf("imported session id = %q", imported.SessionID)
	}
	if imported.Cwd != dstCwd {
		t.Fatalf("imported cwd = %q, want %q", imported.Cwd, dstCwd)
	}
	stored, ok := store.session(imported.SessionID)
	if !ok {
		t.Fatalf("imported session %q missing from the store", imported.SessionID)
	}
	if stored.cwd != dstCwd || stored.encoding != "none" {
		t.Fatalf("stored session = cwd %q encoding %q", stored.cwd, stored.encoding)
	}
	progress, found, err = adapter.SessionTransferProgress(ctx, "op-import")
	if err != nil || !found {
		t.Fatalf("import progress found=%v err=%v", found, err)
	}
	if progress.Kind != sessiondata.SessionTransferImport || progress.State != sessiondata.SessionTransferSucceeded ||
		progress.SessionID != imported.SessionID || progress.Cwd != dstCwd ||
		progress.BytesDone != int64(len(archive.Data)) || progress.BytesTotal != int64(len(archive.Data)) {
		t.Fatalf("import progress = %+v", progress)
	}

	deleted, err := adapter.DeleteSession(ctx, sessiondata.SessionDeleteRequest{SessionID: imported.SessionID, OperationID: "op-delete"})
	if err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if !deleted.Deleted || deleted.SessionID != imported.SessionID {
		t.Fatalf("delete result = %+v", deleted)
	}
	if _, ok := store.session(imported.SessionID); ok {
		t.Fatal("session still in the store after delete")
	}
	// Without an operation id a repeat still deletes safely: dsh-go reports the
	// already absent session as a non-error.
	again, err := adapter.DeleteSession(ctx, sessiondata.SessionDeleteRequest{SessionID: imported.SessionID})
	if err != nil || again.Deleted {
		t.Fatalf("second delete = %+v, %v", again, err)
	}

	// The journal is durable: a fresh adapter over the same directory reads the
	// same operation records.
	reopened := newTransferTestAdapter(t, server, home, journalDir, true)
	progress, found, err = reopened.SessionTransferProgress(ctx, "op-import")
	if err != nil || !found || progress.SessionID != imported.SessionID {
		t.Fatalf("reopened import progress = %+v found=%v err=%v", progress, found, err)
	}
	if _, found, err := reopened.SessionTransferProgress(ctx, "op-missing"); err != nil || found {
		t.Fatalf("missing progress found=%v err=%v", found, err)
	}

	// Every staging directory was cleaned up, on success paths too.
	if entries, err := os.ReadDir(tmpRoot); err != nil || len(entries) != 0 {
		t.Fatalf("staging directories left behind: %v, %v", entries, err)
	}
}

// A repeated import under the same operation id is answered from the journal:
// the pinned session id is generated once, the second call does not reach
// dsh-go, and a failed first attempt's retry reuses the same pinned id.
func TestDSHAdapterImportIsIdempotentByOperationID(t *testing.T) {
	home := t.TempDir()
	srcCwd := t.TempDir()
	dstCwd := t.TempDir()
	journalDir := t.TempDir()
	serverHome := t.TempDir()
	plainCwd := t.TempDir()
	tmpRoot := t.TempDir()
	t.Setenv("TMPDIR", tmpRoot)

	store := &fakeTransferStore{}
	seedTransferSession(t, store, "session-a", srcCwd)
	server := newFakeDSHGoServer(t, store, serverHome)
	adapter := newTransferTestAdapter(t, server, home, journalDir, true)
	ctx := context.Background()

	archive, err := adapter.ExportSession(ctx, sessiondata.SessionExportRequest{SessionID: "session-a"})
	if err != nil {
		t.Fatalf("ExportSession: %v", err)
	}

	// The first attempt fails after dsh-go was asked. The pinned id it minted is
	// recorded so the retry lands on the same session.
	server.mu.Lock()
	server.failOnce["session/import"] = "gateway/internal"
	server.mu.Unlock()
	req := sessiondata.SessionImportRequest{Archive: archive, Cwd: dstCwd, OperationID: "op-retry"}
	if _, err := adapter.ImportSession(ctx, req); err == nil {
		t.Fatal("first import succeeded despite the injected failure")
	}
	failed, found, err := adapter.SessionTransferProgress(ctx, "op-retry")
	if err != nil || !found {
		t.Fatalf("failed progress found=%v err=%v", found, err)
	}
	if failed.State != sessiondata.SessionTransferFailed || failed.Attempts != 1 {
		t.Fatalf("failed progress = %+v", failed)
	}
	if failed.SessionID == "" || !strings.HasPrefix(failed.SessionID, sessionlayout.SessionPrefix) {
		t.Fatalf("failed attempt recorded no pinned id: %+v", failed)
	}
	if entries, err := os.ReadDir(tmpRoot); err != nil || len(entries) != 0 {
		t.Fatalf("failed import left staging directories: %v, %v", entries, err)
	}

	// The retry reuses the pinned id and succeeds.
	imported, err := adapter.ImportSession(ctx, req)
	if err != nil {
		t.Fatalf("retry import: %v", err)
	}
	if imported.SessionID != failed.SessionID {
		t.Fatalf("retry session = %q, want the pinned %q", imported.SessionID, failed.SessionID)
	}
	if _, ok := store.session(imported.SessionID); !ok {
		t.Fatalf("retry did not create %q", imported.SessionID)
	}
	progress, found, err := adapter.SessionTransferProgress(ctx, "op-retry")
	if err != nil || !found {
		t.Fatalf("retry progress found=%v err=%v", found, err)
	}
	if progress.State != sessiondata.SessionTransferSucceeded || progress.Attempts != 2 || progress.SessionID != imported.SessionID {
		t.Fatalf("retry progress = %+v", progress)
	}

	// A third call under the same operation id answers from the journal and
	// never reaches dsh-go again.
	calls := server.callCount("session/import")
	again, err := adapter.ImportSession(ctx, req)
	if err != nil {
		t.Fatalf("repeated import: %v", err)
	}
	if again != imported {
		t.Fatalf("repeated import = %+v, want %+v", again, imported)
	}
	if got := server.callCount("session/import"); got != calls {
		t.Fatalf("repeated import reached dsh-go: calls %d -> %d", calls, got)
	}

	// An empty operation id records nothing: the progress reader finds no entry.
	plain, err := adapter.ImportSession(ctx, sessiondata.SessionImportRequest{Archive: archive, Cwd: plainCwd})
	if err != nil {
		t.Fatalf("unrecorded import: %v", err)
	}
	if plain.SessionID == "" {
		t.Fatal("unrecorded import returned no session id")
	}
	if _, found, _ := adapter.SessionTransferProgress(ctx, ""); found {
		t.Fatal("empty operation id reported a record")
	}
}

// dsh-go's refusal codes map onto the neutral sentinels, so a caller branches
// on the neutral error and never on the runner's code.
func TestDSHAdapterTransferErrorMapping(t *testing.T) {
	cases := []struct {
		code string
		want error
	}{
		{"session/not-found", sessiondata.ErrActionSessionMissing},
		{"workspace/session-active", sessiondata.ErrSessionActive},
		{"session/already-exists", sessiondata.ErrSessionExists},
		{"session/import-archive-invalid", sessiondata.ErrSessionArchiveInvalid},
		{"session/cwd-missing", sessiondata.ErrSessionCwdMissing},
		{"session/cwd-invalid", sessiondata.ErrSessionCwdInvalid},
		{"session/path-invalid", sessiondata.ErrSessionTransferPathInvalid},
		{"gateway/bad-request", sessiondata.ErrSessionTransferInvalidRequest},
		{"gateway/unimplemented", sessionadapter.ErrUnsupportedRunner},
	}
	for _, c := range cases {
		t.Run(c.code, func(t *testing.T) {
			store := &fakeTransferStore{}
			server := newFakeDSHGoServer(t, store, t.TempDir())
			server.mu.Lock()
			server.failAll["session/delete"] = c.code
			server.mu.Unlock()
			adapter := newTransferTestAdapter(t, server, t.TempDir(), t.TempDir(), true)
			_, err := adapter.DeleteSession(context.Background(), sessiondata.SessionDeleteRequest{SessionID: "session-a"})
			if !errors.Is(err, c.want) {
				t.Fatalf("delete error = %v, want %v", err, c.want)
			}
		})
	}
}

// Node dsh carries no file-level transfer on this build: the adapter declares
// no capability for it and a direct call is refused without touching a daemon.
func TestDSHAdapterTransferRefusesNodeDSHSource(t *testing.T) {
	store := &fakeTransferStore{}
	server := newFakeDSHGoServer(t, store, t.TempDir())
	adapter := newTransferTestAdapter(t, server, t.TempDir(), t.TempDir(), false)
	ctx := context.Background()

	if _, err := adapter.ExportSession(ctx, sessiondata.SessionExportRequest{SessionID: "session-a"}); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("node dsh export = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := adapter.ImportSession(ctx, sessiondata.SessionImportRequest{Archive: sessiondata.NewSessionArchive("session-a", "/tmp", []byte("x")), Cwd: "/tmp"}); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("node dsh import = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := adapter.DeleteSession(ctx, sessiondata.SessionDeleteRequest{SessionID: "session-a"}); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("node dsh delete = %v, want ErrUnsupportedRunner", err)
	}
	if server.callCount("session/export")+server.callCount("session/import")+server.callCount("session/delete") != 0 {
		t.Fatalf("node dsh refusal reached the daemon: %v", server.calls)
	}
}
