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

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// settingsTransport stands in for a DSH web gateway that answers the settings
// Remote: the describe answer is configurable, the mutate answer is a script
// of results so a conflict can be followed by a success.
type settingsTransport struct {
	describe    string
	mutate      []string
	mutateCodes []string

	methods []string
	args    []map[string]any
}

func (t *settingsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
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
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	t.methods = append(t.methods, envelope.Method)
	t.args = append(t.args, envelope.Payload.Args)
	var payload string
	switch envelope.Method {
	case "settings/describe":
		payload = fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":true,"value":%s}}`, envelope.RPCID, t.describe)
	case "settings/mutate":
		index := 0
		for _, method := range t.methods {
			if method == "settings/mutate" {
				index++
			}
		}
		index--
		if index < len(t.mutateCodes) && t.mutateCodes[index] != "" {
			payload = fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":false,"error":{"code":%q,"message":"from the runner","details":{"ns":"permission"}}}}`,
				envelope.RPCID, t.mutateCodes[index])
			break
		}
		value := `{}`
		if index < len(t.mutate) && t.mutate[index] != "" {
			value = t.mutate[index]
		}
		payload = fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":true,"value":%s}}`, envelope.RPCID, value)
	default:
		payload = fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":false,"error":{"code":"unimplemented","message":"no such endpoint"}}}`, envelope.RPCID)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(payload)),
		Header:     http.Header{},
	}, nil
}

func permissionDefaultAdapterFor(t *testing.T, transport http.RoundTripper) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{HTTP: func() *http.Client { return &http.Client{Transport: transport} }}).
		Open(sessiondata.Source{
			ID: "dsh-go", Runner: RunnerKind, Home: t.TempDir(),
			Endpoint:               sessiondata.Endpoint{Origin: "http://dsh.test"},
			PermissionWhileRunning: sessiondata.PermissionChangeImmediate,
		})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

func TestDSHPermissionDefaultReadsTheSettingsNamespace(t *testing.T) {
	transport := &settingsTransport{describe: `{"writable":true,"hasDocument":true,"namespaces":[
		{"ns":"permission","value":{"defaultPreset":"read-only"},"revision":3}]}`}
	a := permissionDefaultAdapterFor(t, transport)
	if caps := a.SupportedPermission(); !caps.DefaultRead || !caps.DefaultWrite {
		t.Fatalf("declared caps = %+v, want both default bits", caps)
	}
	read, err := a.PermissionDefault(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != "read-only" || !read.Facts.Writable {
		t.Fatalf("facts = %+v", read.Facts)
	}
	if len(read.Facts.Options) == 0 {
		t.Fatal("the offered presets did not travel")
	}
	if len(transport.methods) != 1 || transport.methods[0] != "settings/describe" {
		t.Fatalf("calls = %v", transport.methods)
	}
	// One client serves Node dsh and dsh-go, so one adapter path answered it.
	if caps := sessionadapter.PermissionCapabilitiesOf(a); !caps.DefaultRead || !caps.DefaultWrite || !caps.Read || !caps.Write {
		t.Fatalf("caps = %+v", caps)
	}
}

// A read-only settings provider answers the value and refuses every write; the
// caller learns it from Writable before it tries.
func TestDSHPermissionDefaultReadOnlyProvider(t *testing.T) {
	transport := &settingsTransport{describe: `{"writable":false,"hasDocument":true,"namespaces":[
		{"ns":"permission","value":{"defaultPreset":"workspace-write"},"revision":1}]}`}
	a := permissionDefaultAdapterFor(t, transport)
	read, err := a.PermissionDefault(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Writable || read.Facts.Current != "workspace-write" {
		t.Fatalf("facts = %+v", read.Facts)
	}
	if _, err := a.SetPermissionDefault(context.Background(), "read-only", sessiondata.PermissionOptions{}); !errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("write on a read-only provider = %v, want ErrPermissionUnavailable", err)
	}
	for _, method := range transport.methods {
		if method == "settings/mutate" {
			t.Fatal("a read-only provider was written to")
		}
	}
}

// The write names the revision it just read and answers the value the settings
// document reports, not the spelling it asked for.
func TestDSHPermissionDefaultWriteNamesTheRevision(t *testing.T) {
	transport := &settingsTransport{
		describe: `{"writable":true,"namespaces":[{"ns":"permission","value":{"defaultPreset":"workspace-write"},"revision":7}]}`,
		mutate:   []string{`{"ns":"permission","value":{"defaultPreset":"danger-full-access"},"revision":8}`},
	}
	a := permissionDefaultAdapterFor(t, transport)
	accepted, err := a.SetPermissionDefault(context.Background(), "danger-full-access", sessiondata.PermissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if accepted != "danger-full-access" {
		t.Fatalf("accepted = %q", accepted)
	}
	if len(transport.methods) != 2 || transport.methods[0] != "settings/describe" || transport.methods[1] != "settings/mutate" {
		t.Fatalf("calls = %v", transport.methods)
	}
	args := transport.args[1]
	if args["ns"] != "permission" || args["expectedRevision"] != float64(7) {
		t.Fatalf("mutate args = %+v", args)
	}
	ops := args["ops"].([]any)
	op := ops[0].(map[string]any)
	if op["op"] != "set" || op["value"] != "danger-full-access" {
		t.Fatalf("op = %+v", op)
	}
	path := op["path"].([]any)
	if len(path) != 1 || path[0] != "defaultPreset" {
		t.Fatalf("path = %+v", path)
	}
}

// A conflict is the runner asking the caller to re-read, so the adapter reads
// again and re-applies once; a second conflict is a refusal.
func TestDSHPermissionDefaultWriteRetriesOneConflict(t *testing.T) {
	transport := &settingsTransport{
		describe:    `{"writable":true,"namespaces":[{"ns":"permission","value":{"defaultPreset":"workspace-write"},"revision":7}]}`,
		mutateCodes: []string{"settings/conflict", ""},
		mutate:      []string{"", `{"ns":"permission","value":{"defaultPreset":"read-only"},"revision":9}`},
	}
	a := permissionDefaultAdapterFor(t, transport)
	accepted, err := a.SetPermissionDefault(context.Background(), "read-only", sessiondata.PermissionOptions{})
	if err != nil {
		t.Fatalf("retry after one conflict: %v", err)
	}
	if accepted != "read-only" {
		t.Fatalf("accepted = %q", accepted)
	}
	if got := strings.Join(transport.methods, ","); got != "settings/describe,settings/mutate,settings/describe,settings/mutate" {
		t.Fatalf("calls = %s", got)
	}

	// Two conflicts in a row: the adapter stops and says the default could not
	// be changed.
	always := &settingsTransport{
		describe:    `{"writable":true,"namespaces":[{"ns":"permission","value":{"defaultPreset":"workspace-write"},"revision":7}]}`,
		mutateCodes: []string{"settings/conflict", "settings/conflict", "settings/conflict"},
	}
	b := permissionDefaultAdapterFor(t, always)
	if _, err := b.SetPermissionDefault(context.Background(), "read-only", sessiondata.PermissionOptions{}); !errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("error after two conflicts = %v, want ErrPermissionUnavailable", err)
	}
	if len(always.methods) != 4 {
		t.Fatalf("calls after two conflicts = %v, want two reads and two writes", always.methods)
	}
}

// An unknown preset is refused before the network, and a runner that refuses
// the value (settings/rejected) or has no settings surface answers unavailable
// with the runner's own words kept.
func TestDSHPermissionDefaultWriteRefusals(t *testing.T) {
	transport := &settingsTransport{describe: `{"writable":true,"namespaces":[{"ns":"permission","value":{"defaultPreset":"workspace-write"},"revision":1}]}`}
	a := permissionDefaultAdapterFor(t, transport)
	if _, err := a.SetPermissionDefault(context.Background(), "writable-everywhere", sessiondata.PermissionOptions{}); !errors.Is(err, sessiondata.ErrPermissionPresetUnknown) {
		t.Fatalf("unknown preset = %v, want ErrPermissionPresetUnknown", err)
	}
	if len(transport.methods) != 0 {
		t.Fatalf("an unknown preset reached the network: %v", transport.methods)
	}

	rejected := &settingsTransport{
		describe:    `{"writable":true,"namespaces":[{"ns":"permission","value":{"defaultPreset":"workspace-write"},"revision":1}]}`,
		mutateCodes: []string{"settings/rejected"},
	}
	if _, err := permissionDefaultAdapterFor(t, rejected).SetPermissionDefault(context.Background(), "read-only", sessiondata.PermissionOptions{}); !errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("rejected write = %v, want ErrPermissionUnavailable", err)
	}

	// A runner with no settings namespace (an older build) reports unavailable
	// rather than a made-up default.
	noNamespace := &settingsTransport{describe: `{"writable":true,"namespaces":[{"ns":"llm-pi-ai","value":{},"revision":1}]}`}
	missing := permissionDefaultAdapterFor(t, noNamespace)
	if _, err := missing.PermissionDefault(context.Background()); !errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("read without the namespace = %v, want ErrPermissionUnavailable", err)
	}
}
