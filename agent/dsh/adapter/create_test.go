package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// createTransport answers each method with the value the test declared for it,
// so one creation can be followed step by step: workspace/create, session/create,
// the gear, then the prompt or the draft.
type createTransport struct {
	methods []string
	args    []map[string]any
	answers map[string]string
	broken  bool
}

func (t *createTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Method  string `json:"method"`
		RPCID   string `json:"rpcId"`
		Payload struct {
			Args map[string]any `json:"args"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	t.methods = append(t.methods, envelope.Method)
	t.args = append(t.args, envelope.Payload.Args)
	if t.broken {
		payload := fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":false,"error":{"code":"gateway/bad-request","message":"no"}}}`, envelope.RPCID)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload)), Header: http.Header{}}, nil
	}
	value, ok := t.answers[envelope.Method]
	if !ok || value == "" {
		value = "null"
	}
	if envelope.Method == "session/create" {
		// The daemon echoes the identity and the route it accepted; a creation
		// whose answer disagrees is refused by the client, so the fake must echo.
		value = echoCreate(envelope.Payload.Args)
	}
	payload := fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":true,"value":%s}}`, envelope.RPCID, value)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload)), Header: http.Header{}}, nil
}

func (t *createTransport) indexOf(method string) int {
	for i, got := range t.methods {
		if got == method {
			return i
		}
	}
	return -1
}

func newCreateAdapter(t *testing.T, transport http.RoundTripper) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{HTTP: func() *http.Client { return &http.Client{Transport: transport} }}).
		Open(sessiondata.Source{
			ID: "dsh-go", Runner: RunnerKind, Home: t.TempDir(),
			Endpoint: sessiondata.Endpoint{Origin: "http://dsh.test"},
		})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

func createAnswers() map[string]string {
	return map[string]string{
		"workspace/create":      `{"workspace":{"workspaceId":"ws-1"}}`,
		"session/create":        `{}`,
		"permissionPresets/set": `{"currentValue":"workspace-write"}`,
		"session/prompt":        `{"accepted":true,"requestId":"r-1"}`,
		"session/setDraft":      `{"accepted":true}`,
	}
}

// echoCreate answers session/create the way the daemon does: the reserved
// identity and the route it installed.
func echoCreate(args map[string]any) string {
	request, _ := args["request"].(map[string]any)
	answer := map[string]any{"sessionId": request["sessionId"]}
	if route, ok := request["modelSelection"].(map[string]any); ok {
		answer["modelSelection"] = route
	}
	raw, _ := json.Marshal(answer)
	return string(raw)
}

// A creation registers the workspace, reserves the identity, writes the gear and
// sends the first message -- in that order, all through the runner.
func TestDSHCreateSessionAppliesOptionsInOrder(t *testing.T) {
	transport := &createTransport{answers: createAnswers()}
	a := newCreateAdapter(t, transport)
	dir := t.TempDir()
	created, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir:              dir,
		Model:            &sessiondata.ModelSelection{Provider: "p", Model: "m", ReasoningEffort: "high"},
		PermissionPreset: "workspace-write",
		Prompt:           "start here",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(created.SessionID, "session-") || created.SourceID != "dsh-go" {
		t.Fatalf("created = %+v", created)
	}
	order := []string{"workspace/create", "session/create", "permissionPresets/set", "session/prompt"}
	last := -1
	for _, method := range order {
		at := transport.indexOf(method)
		if at < 0 || at < last {
			t.Fatalf("%s missing or out of order: %v", method, transport.methods)
		}
		last = at
	}
	create := transport.args[transport.indexOf("session/create")]
	request, _ := create["request"].(map[string]any)
	if request["sessionId"] != created.SessionID || request["workspaceId"] != "ws-1" {
		t.Fatalf("session/create args = %+v", create)
	}
	permission := transport.args[transport.indexOf("permissionPresets/set")]
	if permission["preset"] != "workspace-write" {
		t.Fatalf("permission args = %+v", permission)
	}
}

// A staged launch leaves the words in the composer instead of sending them.
func TestDSHCreateSessionLeavesAStagedPromptAsADraft(t *testing.T) {
	transport := &createTransport{answers: createAnswers()}
	a := newCreateAdapter(t, transport)
	if _, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir: t.TempDir(), Prompt: "not yet", NoSubmit: true,
	}); err != nil {
		t.Fatal(err)
	}
	if transport.indexOf("session/setDraft") < 0 {
		t.Fatalf("no draft was written: %v", transport.methods)
	}
	if transport.indexOf("session/prompt") >= 0 {
		t.Fatalf("a staged launch submitted its prompt: %v", transport.methods)
	}
}

// A caller-owned door opens the session, so the model never reaches
// session/create: the adapter writes the route itself, and a creation that names
// a model ends with it in force.
func TestDSHCreateSessionPinsTheModelAfterACallerOwnedCreation(t *testing.T) {
	transport := &createTransport{answers: createAnswers()}
	a := newCreateAdapter(t, transport)
	a.opts.CreateSession = func(string) (string, bool, error) { return "session-door", true, nil }
	created, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir: t.TempDir(), Model: &sessiondata.ModelSelection{Provider: "p", Model: "m"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.SessionID != "session-door" {
		t.Fatalf("created = %+v", created)
	}
	at := transport.indexOf("session/selectModel")
	if at < 0 {
		t.Fatalf("the route was not written: %v", transport.methods)
	}
	request, _ := transport.args[at]["request"].(map[string]any)
	if request["provider"] != "p" || request["model"] != "m" || request["sessionId"] != "session-door" {
		t.Fatalf("selectModel args = %+v", transport.args[at])
	}
}

// The draft write is also its own verb, for a caller that already holds the
// session: it is the same composer write a staged creation makes.
func TestDSHStageSessionDraftWritesTheComposer(t *testing.T) {
	transport := &createTransport{answers: createAnswers()}
	a := newCreateAdapter(t, transport)
	if err := a.StageSessionDraft(context.Background(), "session-1", "later"); err != nil {
		t.Fatal(err)
	}
	at := transport.indexOf("session/setDraft")
	if at < 0 {
		t.Fatalf("no draft was written: %v", transport.methods)
	}
	if transport.indexOf("session/prompt") >= 0 {
		t.Fatalf("staging a draft sent a prompt: %v", transport.methods)
	}
}

// A caller-reserved identity survives the creation, so a retry reuses that blank
// session instead of opening a second one.
func TestDSHCreateSessionReusesTheReservedIdentity(t *testing.T) {
	transport := &createTransport{answers: createAnswers()}
	a := newCreateAdapter(t, transport)
	if _, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir: t.TempDir(), SessionID: "session-3",
	}); err != nil {
		t.Fatal(err)
	}
	create := transport.args[transport.indexOf("session/create")]
	request, _ := create["request"].(map[string]any)
	if request["sessionId"] != "session-3" {
		t.Fatalf("session/create args = %+v", create)
	}
}

// A directory that is not there is refused before any RPC is spent.
func TestDSHCreateSessionRefusesAMissingDirectory(t *testing.T) {
	transport := &createTransport{answers: createAnswers()}
	a := newCreateAdapter(t, transport)
	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An empty directory is the adapter's own refusal: it has nothing to ask the
	// daemon about. A path that exists but is not a directory is the daemon's to
	// refuse, and that refusal is a creation refusal here.
	if _, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{}); !errors.Is(err, sessiondata.ErrSessionCreateDirInvalid) {
		t.Fatalf("empty dir err = %v, want ErrSessionCreateDirInvalid", err)
	}
	for _, dir := range []string{file, filepath.Join(t.TempDir(), "gone")} {
		if _, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{Dir: dir}); !errors.Is(err, sessiondata.ErrSessionCreateUnavailable) {
			t.Fatalf("dir %q err = %v, want ErrSessionCreateUnavailable", dir, err)
		}
	}
}

// A daemon refusal is a creation refusal, not a bare transport error: the caller
// has to be able to tell "try later" from "this runner cannot".
func TestDSHCreateSessionMapsADaemonRefusal(t *testing.T) {
	transport := &createTransport{answers: createAnswers(), broken: true}
	a := newCreateAdapter(t, transport)
	if _, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{Dir: t.TempDir()}); !errors.Is(err, sessiondata.ErrSessionCreateUnavailable) {
		t.Fatalf("err = %v, want ErrSessionCreateUnavailable", err)
	}
}

// The adapter answers the capability its interface set declares.
func TestDSHCreateSessionIsACapability(t *testing.T) {
	a := newCreateAdapter(t, &createTransport{})
	if !sessionadapter.SessionCreationCapabilitiesOf(a).Create {
		t.Fatal("the DSH adapter does not declare session creation")
	}
}
