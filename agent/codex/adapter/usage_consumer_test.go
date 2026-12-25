package adapter

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

func openCodexUsageAdapterWithBus(t *testing.T, home, logCache, busDir string) (sessionadapter.UsageQueryReader, *consumers.Bus) {
	t.Helper()
	bus, err := consumers.New(codexsessions.NewLog(home, logCache), consumers.Options{
		Dir:       busDir,
		Consumers: []consumers.Consumer{codexUsageCallsConsumer()},
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	setter, ok := a.(interface {
		SetEventSource(*sessionadapter.EventBus)
	})
	if !ok {
		t.Fatal("Codex adapter has no SetEventSource")
	}
	setter.SetEventSource(bus)
	reader, ok := a.(sessionadapter.UsageQueryReader)
	if !ok {
		t.Fatal("Codex adapter implements no UsageQueryReader")
	}
	return reader, bus
}

func TestUsageQueryCodexBusConsumerMatchesDirectFoldAndReadsIncrementally(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := t.TempDir()
	codexUsageFixture(t, home)
	direct := openCodexUsageAdapter(t, home)
	want, err := direct.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	reader, bus := openCodexUsageAdapterWithBus(t, home, t.TempDir(), t.TempDir())
	got, err := reader.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("bus consumer answer differs from direct fold:\nbus=%+v\ndirect=%+v", got.Calls, want.Calls)
	}
	before := bus.Stats().BytesRead
	if before == 0 {
		t.Fatal("the usage query did not read through the consumer bus")
	}
	paths, err := filepath.Glob(filepath.Join(home, "sessions", "2026", "08", "01", "rollout-*"+usageRolloutOne+"*.jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("find rollout: %v %v", paths, err)
	}
	file, err := os.OpenFile(paths[0], os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	line := codexUsageLine("event_msg", "2026-08-01T12:00:21.000Z",
		`{"type":"token_count","info":{"total_token_usage":{"input_tokens":30,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":6,"reasoning_output_tokens":0,"total_tokens":36},"last_token_usage":{"input_tokens":10,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":1,"reasoning_output_tokens":0,"total_tokens":11},"model_context_window":258400}}`) + "\n"
	if _, err := file.WriteString(line); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	got2, err := reader.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got2.Calls) != len(want.Calls)+1 {
		t.Fatalf("calls after append = %d, want %d", len(got2.Calls), len(want.Calls)+1)
	}
	after := bus.Stats().BytesRead
	if after <= before || after-before > int64(len(line)+512) {
		t.Fatalf("Bus bytes read after append = %d (before %d, appended line %d)", after-before, before, len(line))
	}
}
