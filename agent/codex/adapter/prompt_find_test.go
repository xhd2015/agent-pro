package adapter

import (
	"context"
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

// Codex implements only the send half of the prompt capabilities. The two steer
// capabilities are absent interfaces, which is what makes them statically
// unsupported instead of silently downgraded.
func TestCodexPromptCapabilitiesAreSendOnly(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adapter.(sessionadapter.PromptSender); !ok {
		t.Fatal("codex does not implement PromptSender")
	}
	if _, ok := adapter.(sessionadapter.CommittedPromptFinder); !ok {
		t.Fatal("codex does not implement CommittedPromptFinder")
	}
	if _, ok := adapter.(sessionadapter.PromptSteerSender); ok {
		t.Fatal("codex implements PromptSteerSender")
	}
	if _, ok := adapter.(sessionadapter.PendingPromptSteerer); ok {
		t.Fatal("codex implements PendingPromptSteerer")
	}
	caps := sessionadapter.PromptCapabilitiesOf(adapter)
	if !caps.Send || caps.SendSteer || caps.SteerPending {
		t.Fatalf("codex prompt capabilities = %+v, want send only", caps)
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
