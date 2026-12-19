package adapter

import (
	"context"
	"errors"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func openCompactionSummaryAdapter(t *testing.T, home string) *Adapter {
	t.Helper()
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	return a.(*Adapter)
}

// A rollout fold that recorded its response id answers by that id alone: the
// app-server is not needed and is not dialed.
func TestCodexCompactionSummaryAnswersByRolloutResponseID(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := shortHome(t)
	sid := "019f283a-ffff-7fff-ffff-ffffffffff93"
	writeMessagesRollout(t, home, sid,
		`{"timestamp":"2026-08-01T12:00:02Z","type":"compacted","payload":{"message":"from response","compaction_response_id":"resp_1"}}`,
		`{"timestamp":"2026-08-01T12:05:02Z","type":"compacted","payload":{"message":"another fold","compaction_response_id":"resp_2"}}`,
	)
	a := openCompactionSummaryAdapter(t, home)
	got, err := a.CompactionSummary(context.Background(), sid, sessiondata.CompactionAddress{CompactionID: "resp_1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "from response" {
		t.Fatalf("summary = %+v", got)
	}
}

// A contextCompaction item's id is resolved through the item store's own
// timestamps: the nearest rollout fold is the one that item completed at.
func TestCodexCompactionSummaryByItemIDMatchesNearestRolloutFold(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := shortHome(t)
	sid := "019f283a-ffff-7fff-ffff-ffffffffff94"
	startFakeHistory(t, home, &fakeHistory{items: []string{
		`{"type":"contextCompaction","id":"cx-1"}`,
	}})
	writeMessagesRollout(t, home, sid,
		`{"timestamp":"1970-01-01T00:00:01.001Z","type":"compacted","payload":{"message":"nearest fold","compaction_response_id":""}}`,
		`{"timestamp":"1970-01-01T00:00:05.000Z","type":"compacted","payload":{"message":"far fold","compaction_response_id":""}}`,
	)
	a := openCompactionSummaryAdapter(t, home)
	got, err := a.CompactionSummary(context.Background(), sid, sessiondata.CompactionAddress{CompactionID: "cx-1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "nearest fold" {
		t.Fatalf("summary = %+v, want the fold nearest the item's completedAtMs", got)
	}
}

func TestCodexCompactionSummaryRefusesFoldsWithoutReadableText(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	t.Run("no rollout fold", func(t *testing.T) {
		home := shortHome(t)
		sid := "019f283a-ffff-7fff-ffff-ffffffffff95"
		startFakeHistory(t, home, &fakeHistory{items: []string{
			`{"type":"contextCompaction","id":"cx-2"}`,
		}})
		writeMessagesRollout(t, home, sid)
		a := openCompactionSummaryAdapter(t, home)
		_, err := a.CompactionSummary(context.Background(), sid, sessiondata.CompactionAddress{CompactionID: "cx-2"})
		if !errors.Is(err, sessiondata.ErrCompactionSummaryUnavailable) {
			t.Fatalf("err = %v, want ErrCompactionSummaryUnavailable", err)
		}
	})
	t.Run("fold recorded no message", func(t *testing.T) {
		home := shortHome(t)
		sid := "019f283a-ffff-7fff-ffff-ffffffffff96"
		startFakeHistory(t, home, &fakeHistory{items: []string{
			`{"type":"contextCompaction","id":"cx-3"}`,
		}})
		writeMessagesRollout(t, home, sid,
			`{"timestamp":"1970-01-01T00:00:01.001Z","type":"compacted","payload":{"message":"","compaction_response_id":""}}`,
		)
		a := openCompactionSummaryAdapter(t, home)
		_, err := a.CompactionSummary(context.Background(), sid, sessiondata.CompactionAddress{CompactionID: "cx-3"})
		if !errors.Is(err, sessiondata.ErrCompactionSummaryUnavailable) {
			t.Fatalf("err = %v, want ErrCompactionSummaryUnavailable", err)
		}
	})
	t.Run("item absent from the store", func(t *testing.T) {
		home := shortHome(t)
		sid := "019f283a-ffff-7fff-ffff-ffffffffff9a"
		startFakeHistory(t, home, &fakeHistory{items: []string{
			`{"type":"userMessage","id":"u1","content":[{"type":"text","text":"hi"}]}`,
		}})
		writeMessagesRollout(t, home, sid,
			`{"timestamp":"1970-01-01T00:00:01.001Z","type":"compacted","payload":{"message":"some other fold","compaction_response_id":""}}`,
		)
		a := openCompactionSummaryAdapter(t, home)
		_, err := a.CompactionSummary(context.Background(), sid, sessiondata.CompactionAddress{CompactionID: "cx-missing"})
		if !errors.Is(err, sessiondata.ErrCompactionSummaryUnavailable) {
			t.Fatalf("err = %v, want ErrCompactionSummaryUnavailable", err)
		}
	})
	t.Run("only a source command id", func(t *testing.T) {
		home := shortHome(t)
		sid := "019f283a-ffff-7fff-ffff-ffffffffff97"
		writeMessagesRollout(t, home, sid,
			`{"timestamp":"2026-08-01T12:00:02Z","type":"compacted","payload":{"message":"some text","compaction_response_id":"resp_x"}}`,
		)
		a := openCompactionSummaryAdapter(t, home)
		_, err := a.CompactionSummary(context.Background(), sid, sessiondata.CompactionAddress{SourceCommandID: "c1"})
		if !errors.Is(err, sessiondata.ErrCompactionSummaryUnavailable) {
			t.Fatalf("err = %v, want ErrCompactionSummaryUnavailable", err)
		}
	})
}

func TestCodexCompactionSummaryForUnknownSessionIsNotFound(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := shortHome(t)
	a := openCompactionSummaryAdapter(t, home)
	_, err := a.CompactionSummary(context.Background(), "019f283a-ffff-7fff-ffff-ffffffffff98", sessiondata.CompactionAddress{CompactionID: "cx-x"})
	if !errors.Is(err, sessiondata.ErrCompactionSummaryNotFound) {
		t.Fatalf("err = %v, want ErrCompactionSummaryNotFound", err)
	}
}

// The item-store transcript row carries the fold address that resolves its
// summary; on a legacy rollout the recorded response id is the address.
func TestCodexTranscriptCarriesCompactionAddresses(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	t.Run("item store", func(t *testing.T) {
		home := shortHome(t)
		startFakeHistory(t, home, &fakeHistory{items: []string{
			`{"type":"contextCompaction","id":"cx-9"}`,
		}})
		a := openCompactionSummaryAdapter(t, home)
		page, err := a.Transcript(context.Background(), "thread-1", sessiondata.Query{Direction: sessiondata.Backward, Limit: 10, IncludeTools: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Rows) != 1 || page.Rows[0].Kind != "command" {
			t.Fatalf("rows = %+v", page.Rows)
		}
		if page.Rows[0].Compaction == nil || page.Rows[0].Compaction.CompactionID != "cx-9" {
			t.Fatalf("compaction address = %+v", page.Rows[0].Compaction)
		}
	})
	t.Run("legacy rollout", func(t *testing.T) {
		home := shortHome(t)
		sid := "019f283a-ffff-7fff-ffff-ffffffffff99"
		startFakeHistory(t, home, &fakeHistory{legacy: true})
		writeMessagesRollout(t, home, sid,
			`{"timestamp":"2026-08-01T12:00:02Z","type":"compacted","payload":{"message":"legacy summary","compaction_response_id":"resp_7"}}`,
			`{"timestamp":"2026-08-01T12:05:02Z","type":"compacted","payload":{"message":"no identity","compaction_response_id":""}}`,
		)
		a := openCompactionSummaryAdapter(t, home)
		page, err := a.Transcript(context.Background(), sid, sessiondata.Query{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Rows) != 2 {
			t.Fatalf("rows = %+v", page.Rows)
		}
		if page.Rows[0].Ref != "resp_7" || page.Rows[0].Compaction == nil || page.Rows[0].Compaction.CompactionID != "resp_7" {
			t.Fatalf("first fold = %+v address=%+v", page.Rows[0], page.Rows[0].Compaction)
		}
		if page.Rows[1].Compaction != nil {
			t.Fatalf("a fold with no recorded identity invented an address: %+v", page.Rows[1].Compaction)
		}
	})
}

var _ sessionadapter.CompactionSummaryReader = (*Adapter)(nil)
