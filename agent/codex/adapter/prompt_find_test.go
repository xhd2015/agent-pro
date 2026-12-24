package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func writeCodexRollout(t *testing.T, home, id string, lines ...string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "12", "18")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-12-18T10-00-00-"+id+".jsonl")
	body := `{"timestamp":"2026-12-18T10:00:00.000Z","type":"session_meta","payload":{"id":"` + id + `"}}` + "\n"
	for _, line := range lines {
		body += line + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The queue and steer interfaces are implemented, but gated on the Codex CLI
// version: a build older than the queue API must answer unsupported, so the
// bits stay false and no control is drawn for it.
func TestCodexPromptCapabilitiesFollowTheVersion(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := t.TempDir()
	adapter, err := NewFactory(Options{CodexVersion: func(context.Context) (string, error) {
		return "codex-cli 0.180.0", nil
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adapter.(sessionadapter.PromptSender); !ok {
		t.Fatal("codex does not implement PromptSender")
	}
	if _, ok := adapter.(sessionadapter.CommittedPromptFinder); !ok {
		t.Fatal("codex does not implement CommittedPromptFinder")
	}
	if _, ok := adapter.(sessionadapter.PromptSteerSender); !ok {
		t.Fatal("codex does not implement PromptSteerSender")
	}
	if _, ok := adapter.(sessionadapter.PendingPromptSteerer); !ok {
		t.Fatal("codex does not implement PendingPromptSteerer")
	}
	caps := sessionadapter.PromptCapabilitiesOf(adapter)
	if !caps.Send || !caps.SendSteer || !caps.SteerPending || !caps.QueueEdit || !caps.QueueRemove {
		t.Fatalf("0.180.0 prompt capabilities = %+v, want all prompt bits", caps)
	}
	if !adapter.(*Adapter).SupportedQueue() {
		t.Fatal("0.180.0 queue support is false")
	}

	// The oldest build that has the methods is supported; the build before it
	// is not, and an unreadable version claims nothing.
	older, err := NewFactory(Options{CodexVersion: func(context.Context) (string, error) {
		return "codex-cli 0.178.0", nil
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if caps := sessionadapter.PromptCapabilitiesOf(older); !caps.Send || caps.SendSteer || caps.SteerPending || caps.QueueEdit || caps.QueueRemove {
		t.Fatalf("0.178.0 prompt capabilities = %+v, want send only", caps)
	}
	if older.(*Adapter).SupportedQueue() {
		t.Fatal("0.178.0 queue support is true")
	}
	if _, err := older.(*Adapter).SendSteer(context.Background(), "sess", sessiondata.Prompt{Text: "hi"}); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("old version steer err = %v, want ErrUnsupportedRunner", err)
	}
	if err := older.(*Adapter).EditPendingPrompt(context.Background(), "sess", "m1", "hi"); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("old version edit err = %v, want ErrUnsupportedRunner", err)
	}
}

func TestCodexFindCommittedPromptReadsTheRolloutIdentity(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := t.TempDir()
	const id = "01a27cac-5e05-7791-b85d-c6b7413494f3"
	writeCodexRollout(t, home, id,
		`{"timestamp":"2026-12-18T10:01:00.000Z","type":"response_item","payload":{"type":"message","role":"user","client_id":"req-1","text":"hello codex"}}`,
		`{"timestamp":"2026-12-18T10:02:00.000Z","type":"response_item","payload":{"type":"message","role":"user","client_id":"req-2","text":"second"}}`,
	)
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	msg, ok, err := adapter.(*Adapter).FindCommittedPrompt(context.Background(), id, "req-1")
	if err != nil || !ok {
		t.Fatalf("FindCommittedPrompt = %v %v %v", msg, ok, err)
	}
	if msg.Kind != "user" || msg.RequestID != "req-1" || msg.Text != "hello codex" {
		t.Fatalf("message = %+v", msg)
	}
	if _, ok, _ := adapter.(*Adapter).FindCommittedPrompt(context.Background(), id, "missing"); ok {
		t.Fatal("an unknown request id was reported committed")
	}
}

func TestCodexSendIsIdempotentForACommittedRequestID(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := t.TempDir()
	const id = "01a27cac-5e05-7791-b85d-c6b7413494f3"
	writeCodexRollout(t, home, id,
		`{"timestamp":"2026-12-18T10:01:00.000Z","type":"response_item","payload":{"type":"message","role":"user","client_id":"req-once","text":"hello codex"}}`,
	)
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := adapter.(*Adapter).Send(context.Background(), id, sessiondata.Prompt{Text: "hello codex", RequestID: "req-once"})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if receipt.RequestID != "req-once" {
		t.Fatalf("receipt = %+v", receipt)
	}
}
