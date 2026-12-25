package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

func openUsageAdapterWithBus(t *testing.T, home, busDir string) (sessionadapter.UsageQueryReader, *consumers.Bus) {
	t.Helper()
	store, err := dshsessions.NewStore(dshsessions.Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	bus, err := consumers.New(store, consumers.Options{
		Dir:       busDir,
		Consumers: []consumers.Consumer{usageCallsConsumer()},
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	setter, ok := a.(interface{ SetEventSource(*consumers.Bus) })
	if !ok {
		t.Fatal("DSH adapter has no SetEventSource")
	}
	setter.SetEventSource(bus)
	reader, ok := a.(sessionadapter.UsageQueryReader)
	if !ok {
		t.Fatal("DSH adapter implements no UsageQueryReader")
	}
	return reader, bus
}

func TestUsageQueryDSHBusConsumerMatchesDirectFoldAndReadsIncrementally(t *testing.T) {
	home := dshUsageHome(t)
	direct := openUsageAdapter(t, home)
	want, err := direct.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	reader, bus := openUsageAdapterWithBus(t, home, t.TempDir())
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

	base, _, _, _ := dshUsageFixture()
	path := filepath.Join(home, "sessions", "project", "s-usage-a", "session.v4.jsonl")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"type":"assistant/message","seq":8,"time":%d,"data":{"usage":{"inputTokens":9,"outputTokens":2},"message":{"source":{"provider":"p-append","model":"m-append"}}}}`+"\n", base+7000)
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
	found := false
	for _, call := range got2.Calls {
		if call.SessionID == "s-usage-a" && call.Provider == "p-append" && call.TotalTokens == 11 {
			found = true
		}
	}
	if !found {
		t.Fatalf("appended call missing from %+v", got2.Calls)
	}
	after := bus.Stats().BytesRead
	if after <= before || after-before > int64(len(line)+512) {
		t.Fatalf("Bus bytes read after append = %d (before %d, appended line %d); the fold re-read too much", after-before, before, len(line))
	}

	// A fresh process/bus over the same record cache is a cache hit for the
	// unchanged sessions: no log bytes are read again.
	freshReader, freshBus := openUsageAdapterWithBus(t, home, bus.CacheDir())
	got3, err := freshReader.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got3.Calls) != len(got2.Calls) {
		t.Fatalf("persisted bus answer calls = %d, want %d", len(got3.Calls), len(got2.Calls))
	}
	if bytes := freshBus.Stats().BytesRead; bytes != 0 {
		t.Fatalf("fresh bus re-read %d bytes despite its persisted checkpoint", bytes)
	}
}
