package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func dshPermissionSnapshot(t *testing.T, preset string, fresh bool) sessiondata.FoldSnapshot {
	t.Helper()
	state := map[string]any{
		"preset": map[string]any{
			"seq": 1, "time": 1, "type": "permission/preset",
			"data": map[string]any{"preset": preset},
		},
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	return sessiondata.FoldSnapshot{
		SessionID: "s-gear", CaughtUp: true, Fresh: fresh, Size: 123,
		Values: map[string]json.RawMessage{folds.PermissionID: raw},
	}
}

func TestDSHPermissionReadsFoldAndReportsPending(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	current := dshPermissionSnapshot(t, "workspace-write", true)
	a.peekFold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return current, true
	}
	read, err := a.Permission(context.Background(), "s-gear")
	if err != nil {
		t.Fatal(err)
	}
	if read.Pending {
		t.Fatal("a fresh fold answered pending")
	}
	if read.Facts.Current != "workspace-write" || !read.Facts.Recorded {
		t.Fatalf("read = %+v", read)
	}
	if len(read.Facts.Options) == 0 {
		t.Fatal("the runner's offered presets did not travel")
	}
	for _, option := range read.Facts.Options {
		if option.Value == "workspace-write" {
			return
		}
	}
	t.Fatalf("workspace-write missing from options: %+v", read.Facts.Options)
}

func TestDSHPermissionReportsPendingForAStaleFold(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	stale := dshPermissionSnapshot(t, "workspace-write", false)
	a.peekFold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return stale, true
	}
	read, err := a.Permission(context.Background(), "s-gear")
	if err != nil {
		t.Fatal(err)
	}
	if !read.Pending {
		t.Fatalf("a stale fold answered %+v", read)
	}
}

func TestDSHPermissionWithoutARecordAnswersEmptyFacts(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	a.peekFold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{SessionID: "s-cold", Fresh: true, CaughtUp: true}, true
	}
	read, err := a.Permission(context.Background(), "s-cold")
	if err != nil {
		t.Fatal(err)
	}
	if read.Pending || read.Facts.Current != "" || read.Facts.Recorded {
		t.Fatalf("a session with no policy row answered %+v", read)
	}
}

func TestDSHSetPermissionWritesThroughTheWebClient(t *testing.T) {
	transport := &createTransport{answers: createAnswers()}
	transport.answers["permissionPresets/set"] = `{"currentValue":"read-only"}`
	a := newCreateAdapter(t, transport)

	current, err := a.SetPermission(context.Background(), "session-gear", "read-only", sessiondata.PermissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if current != "read-only" {
		t.Fatalf("current = %q", current)
	}
	at := transport.indexOf("permissionPresets/set")
	if at < 0 {
		t.Fatalf("permission write did not reach the runner: %v", transport.methods)
	}
	if got := transport.args[at]["preset"]; got != "read-only" {
		t.Fatalf("preset = %v", got)
	}
	if got := transport.args[at]["sessionId"]; got != "session-gear" {
		t.Fatalf("sessionId = %v", got)
	}
}

type permissionRefusalTransport struct {
	code    string
	message string
	calls   int
}

func (t *permissionRefusalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	var request struct {
		RPCID string `json:"rpcId"`
	}
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, err
	}
	t.calls++
	payload := fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":false,"error":{"code":%q,"message":%q}}}`,
		request.RPCID, t.code, t.message)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(payload)),
	}, nil
}

func newPermissionRefusalAdapter(t *testing.T, transport http.RoundTripper) *Adapter {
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

func TestDSHSetPermissionMapsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    string
		message string
		want    error
	}{
		{name: "unknown preset", code: "gateway/bad-request", message: `unknown permission preset "turbo"`, want: sessiondata.ErrPermissionPresetUnknown},
		{name: "busy", code: "session/busy", message: "cannot change permission while a turn is running", want: sessiondata.ErrPermissionUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &permissionRefusalTransport{code: tc.code, message: tc.message}
			a := newPermissionRefusalAdapter(t, transport)
			_, err := a.SetPermission(context.Background(), "session-gear", "turbo", sessiondata.PermissionOptions{})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("the runner's wording was lost: %v", err)
			}
		})
	}
}

func TestDSHSetPermissionKeepsTransportErrorsUntouched(t *testing.T) {
	transport := &permissionRefusalTransport{code: "gateway/internal", message: "backend broke"}
	a := newPermissionRefusalAdapter(t, transport)
	_, err := a.SetPermission(context.Background(), "session-gear", "read-only", sessiondata.PermissionOptions{})
	if err == nil {
		t.Fatal("a transport/backend failure was accepted")
	}
	if errors.Is(err, sessiondata.ErrPermissionPresetUnknown) || errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("a backend failure was misreported as a permission refusal: %v", err)
	}
}

// One adapter serves both dsh and dsh-go; only the source knows which backend
// answers permissionPresets/set, so the while-running effect follows the source.
func TestDSHSupportedPermissionFollowsSource(t *testing.T) {
	for _, tc := range []struct {
		name   string
		effect sessiondata.PermissionChangeEffect
		want   sessiondata.PermissionChangeEffect
	}{
		{name: "immediate", effect: sessiondata.PermissionChangeImmediate, want: sessiondata.PermissionChangeImmediate},
		{name: "next-turn", effect: sessiondata.PermissionChangeNextTurn, want: sessiondata.PermissionChangeNextTurn},
		{name: "unsupported", effect: "", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter, err := NewFactory().Open(sessiondata.Source{
				ID: "dsh", Runner: RunnerKind, Home: t.TempDir(),
				PermissionWhileRunning: tc.effect,
			})
			if err != nil {
				t.Fatal(err)
			}
			a := adapter.(*Adapter)
			declared := a.SupportedPermission()
			if !declared.Read || !declared.Write || declared.WhileRunning != tc.want {
				t.Fatalf("SupportedPermission = %+v, want while %q", declared, tc.want)
			}
			if caps := sessionadapter.PermissionCapabilitiesOf(a); !caps.Read || !caps.Write || caps.WhileRunning != tc.want {
				t.Fatalf("PermissionCapabilitiesOf = %+v, want while %q", caps, tc.want)
			}
		})
	}
}
