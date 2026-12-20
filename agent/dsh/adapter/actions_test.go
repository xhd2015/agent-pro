package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The session actions against a declared daemon: the archive set, a history
// edit, an appended batch, a compaction and the model route read.
//
// The refusal half is the reason this file exists. A caller maps these onto HTTP
// statuses, and it does that by errors.Is on the neutral error -- so a runner
// that quietly returned its own code back would leave every refusal looking like
// a transport failure at 502.

// actionDaemon answers DSH RPCs from a declared table and records what it served.
type actionDaemon struct {
	server *httptest.Server
	calls  []string
	values map[string]string
	codes  map[string]string
}

func newActionDaemon(t *testing.T) *actionDaemon {
	t.Helper()
	daemon := &actionDaemon{values: map[string]string{}, codes: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/api/")
		daemon.calls = append(daemon.calls, method)
		var body struct {
			RPCID string `json:"rpcId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if code := daemon.codes[method]; code != "" {
			_, _ = w.Write([]byte(`{"type":"server-response","rpcId":"` + body.RPCID +
				`","result":{"ok":false,"error":{"code":"` + code + `","message":"refused"}}}`))
			return
		}
		value := daemon.values[method]
		if value == "" {
			value = "null"
		}
		_, _ = w.Write([]byte(`{"type":"server-response","rpcId":"` + body.RPCID +
			`","result":{"ok":true,"value":` + value + `}}`))
	})
	daemon.server = httptest.NewServer(mux)
	t.Cleanup(daemon.server.Close)
	return daemon
}

// openAgainst opens one adapter whose endpoint is the declared daemon. The home
// is a directory of its own so no real store is read.
func (d *actionDaemon) openAgainst(t *testing.T) *Adapter {
	t.Helper()
	src := sessiondata.Source{
		ID:       "dsh-default",
		Runner:   RunnerKind,
		Home:     t.TempDir(),
		Endpoint: sessiondata.Endpoint{Origin: d.server.URL},
	}
	adapter, err := NewFactory(Options{HTTP: d.server.Client}).Open(src)
	if err != nil {
		t.Fatalf("open adapter: %v", err)
	}
	return adapter.(*Adapter)
}

func TestDSHArchiveKeepsTheDaemonsSetAndItsRefusal(t *testing.T) {
	ctx := context.Background()
	daemon := newActionDaemon(t)
	daemon.values["workspace/archiveSession"] = `{"archivedSessionIds":["s-1","s-2"]}`
	adapter := daemon.openAgainst(t)

	result, err := adapter.ArchiveSession(ctx, "s-1", sessiondata.ArchiveOptions{})
	if err != nil {
		t.Fatalf("archive: %v", err)
	}
	if len(result.SessionIDs) != 2 {
		t.Fatalf("archived set = %+v", result)
	}
	unarchived, err := adapter.UnarchiveSession(ctx, "s-1")
	if err != nil {
		t.Fatalf("unarchive: %v", err)
	}
	if len(unarchived.SessionIDs) != 0 {
		t.Fatalf("unarchive answered %+v", unarchived)
	}

	daemon.codes["workspace/archiveSession"] = "workspace/session-active"
	_, err = adapter.ArchiveSession(ctx, "s-1", sessiondata.ArchiveOptions{})
	if !errors.Is(err, sessiondata.ErrSessionActive) {
		t.Fatalf("err = %v, want ErrSessionActive", err)
	}
	var refusal *sessiondata.Refusal
	if !errors.As(err, &refusal) || refusal.Code != "workspace/session-active" {
		t.Fatalf("refusal = %+v (%v)", refusal, err)
	}
}

func TestDSHEditAndInjectAnswerNeutralRefusals(t *testing.T) {
	ctx := context.Background()
	daemon := newActionDaemon(t)
	daemon.values["session/edit"] = `{"seq":12,"started":false}`
	daemon.values["session/inject"] = `{"seqs":[8,9],"callSeqs":[10],"resultSeqs":[11],"started":true}`
	adapter := daemon.openAgainst(t)

	edit, err := adapter.EditMessages(ctx, "s-1", "req-1", []sessiondata.MessageEdit{{Seq: 7, Delete: true}}, sessiondata.EditOptions{NoWake: true})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if edit.Seq != 12 || edit.Started {
		t.Fatalf("edit = %+v", edit)
	}
	injected, err := adapter.InjectMessages(ctx, "s-1", "req-2", []sessiondata.InjectedMessage{{Kind: "user", Text: "hi"}})
	if err != nil {
		t.Fatalf("inject: %v", err)
	}
	if len(injected.Seqs) != 2 || len(injected.CallSeqs) != 1 || !injected.Started {
		t.Fatalf("inject = %+v", injected)
	}

	daemon.codes["session/edit"] = "session/edit-rejected"
	if _, err := adapter.EditMessages(ctx, "s-1", "req-3", []sessiondata.MessageEdit{{Seq: 7, Delete: true}}, sessiondata.EditOptions{}); !errors.Is(err, sessiondata.ErrEditRejected) {
		t.Fatalf("edit refusal = %v, want ErrEditRejected", err)
	}
	daemon.codes["session/inject"] = "session/inject-unavailable"
	if _, err := adapter.InjectMessages(ctx, "s-1", "req-4", []sessiondata.InjectedMessage{{Kind: "user", Text: "hi"}}); !errors.Is(err, sessiondata.ErrInjectUnavailable) {
		t.Fatalf("inject refusal = %v, want ErrInjectUnavailable", err)
	}
}

func TestDSHCompactReportsTheNewSession(t *testing.T) {
	daemon := newActionDaemon(t)
	daemon.values["session/compactIntoNew"] = `{"sessionId":"s-2"}`
	adapter := daemon.openAgainst(t)

	compacted, err := adapter.CompactIntoNew(context.Background(), "s-1")
	if err != nil {
		t.Fatalf("compact: %v", err)
	}
	if compacted.SessionID != "s-2" {
		t.Fatalf("compacted = %+v", compacted)
	}
	// A daemon that answers without a session id has not compacted anything: the
	// failure is the daemon's own contract, so it stays an error rather than an
	// empty replacement nobody can address.
	daemon.values["session/compactIntoNew"] = `{}`
	if _, err := adapter.CompactIntoNew(context.Background(), "s-1"); err == nil {
		t.Fatal("an answer with no session id was reported as a compaction")
	}
}

func TestDSHSessionModelReadsBothRoutes(t *testing.T) {
	daemon := newActionDaemon(t)
	daemon.values["session/projections"] = `{"values":{"modelSelection":{"next":{"provider":"p","model":"m2","reasoningEffort":"high"},"lastUsed":{"provider":"p","model":"m1"}}}}`
	adapter := daemon.openAgainst(t)

	routes, err := adapter.SessionModel(context.Background(), "s-1")
	if err != nil {
		t.Fatalf("session model: %v", err)
	}
	if routes.Next == nil || routes.Next.Model != "m2" || routes.Next.ReasoningEffort != "high" {
		t.Fatalf("next = %+v", routes.Next)
	}
	if routes.LastUsed == nil || routes.LastUsed.Model != "m1" {
		t.Fatalf("lastUsed = %+v", routes.LastUsed)
	}
}

// The fork policy is answered before anything is forked: the pre-flight and the
// run make the same three checks, so a caller that refuses after the pre-flight
// and a caller that learns it from the run report the same reason.
func TestDSHForkRefusesBeforeItTalksToTheDaemon(t *testing.T) {
	ctx := context.Background()
	daemon := newActionDaemon(t)
	adapter := daemon.openAgainst(t)

	checkouts := map[string]string{"source": "/w/one", "child": "/w/two"}
	read := func(id string) (sessiondata.ForkSessionInfo, error) {
		cwd, ok := checkouts[id]
		if !ok {
			return sessiondata.ForkSessionInfo{}, errors.New("unknown session")
		}
		return sessiondata.ForkSessionInfo{ID: id, Cwd: cwd}, nil
	}

	if err := adapter.CheckFork(ctx, "missing", sessiondata.ForkOptions{Cwd: "/w/two", ReadSession: read}); !errors.Is(err, sessiondata.ErrForkSourceMissing) {
		t.Fatalf("unknown source = %v, want ErrForkSourceMissing", err)
	}
	if err := adapter.CheckFork(ctx, "source", sessiondata.ForkOptions{Cwd: "/w/one", ReadSession: read}); !errors.Is(err, sessiondata.ErrForkSameCheckout) {
		t.Fatalf("same checkout = %v, want ErrForkSameCheckout", err)
	}
	if err := adapter.CheckFork(ctx, "source", sessiondata.ForkOptions{Cwd: "/w/two", Resume: "child", ReadSession: func(string) (sessiondata.ForkSessionInfo, error) {
		return sessiondata.ForkSessionInfo{ID: "child", Cwd: "/w/three"}, nil
	}}); !errors.Is(err, sessiondata.ErrForkChildElsewhere) {
		t.Fatalf("child elsewhere = %v, want ErrForkChildElsewhere", err)
	}
	if err := adapter.CheckFork(ctx, "source", sessiondata.ForkOptions{Cwd: "/w/two", ReadSession: read}); err != nil {
		t.Fatalf("valid fork refused: %v", err)
	}
	if len(daemon.calls) != 0 {
		t.Fatalf("a pre-flight talked to the daemon: %v", daemon.calls)
	}
}
