package sessions

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func retryTestEvent(seq int64, kind, data string) Event {
	return Event{Seq: seq, Time: 100 + seq, Type: kind, Data: json.RawMessage(data)}
}

func requireRetryRow(t *testing.T, row Message, state string, attempt, maxRetries int, mode string) *Retry {
	t.Helper()
	if row.Kind != KindRetry || row.Retry == nil {
		t.Fatalf("row=%+v, want retry", row)
	}
	retry := row.Retry
	if retry.State != state || retry.Attempt != attempt || retry.MaxRetries != maxRetries || retry.Mode != mode {
		t.Fatalf("retry=%+v, want state=%q attempt=%d max=%d mode=%q", retry, state, attempt, maxRetries, mode)
	}
	return retry
}

func assertUniqueSeqOrd(t *testing.T, rows []Message) {
	t.Helper()
	seen := map[[2]int64]bool{}
	for _, row := range rows {
		key := [2]int64{row.Seq, int64(row.Ord)}
		if seen[key] {
			t.Fatalf("duplicate row identity seq=%d ord=%d rows=%+v", row.Seq, row.Ord, rows)
		}
		seen[key] = true
	}
}

func TestProjectRetryWaitingStartedRecovered(t *testing.T) {
	events := []Event{
		retryTestEvent(1, "llm/retry", `{"retryId":"r1","turn":1,"step":1,"provider":"p","mode":"normal","policyKey":"k","retry":1,"maxRetries":2,"delayMs":1000,"failure":{"code":"SERVER","message":"502 bad gateway","providerCode":"upstream_error"}}`),
		retryTestEvent(2, "llm/retry-started", `{"retryId":"r1","turn":1,"step":1,"retry":1}`),
		retryTestEvent(3, "assistant/message", `{"message":{"content":[{"type":"text","text":"ok"}]}}`),
	}
	rows := Project(events)
	if len(rows) != 4 {
		t.Fatalf("rows=%d kinds=%v want 4", len(rows), kindsOf(rows))
	}
	assertUniqueSeqOrd(t, rows)
	waiting := requireRetryRow(t, rows[0], RetryWaiting, 1, 2, "normal")
	if waiting.DelayMs != 1000 || waiting.Failure == nil || waiting.Failure.Code != "SERVER" ||
		waiting.Failure.Message != "502 bad gateway" || waiting.Failure.ProviderCode != "upstream_error" {
		t.Fatalf("waiting retry=%+v", waiting)
	}
	if rows[0].Ref == "" || rows[1].Ref != rows[0].Ref || rows[2].Ref != rows[0].Ref {
		t.Fatalf("retry refs = %q %q %q", rows[0].Ref, rows[1].Ref, rows[2].Ref)
	}
	requireRetryRow(t, rows[1], RetryRetrying, 1, 2, "normal")
	if rows[1].Retry.StartedAt != 102 || rows[1].Retry.Failure == nil || rows[1].Retry.Failure.Code != "SERVER" {
		t.Fatalf("retrying=%+v", rows[1].Retry)
	}
	recovered := requireRetryRow(t, rows[2], RetryRecovered, 1, 2, "normal")
	if recovered.StartedAt != 102 || rows[2].Seq != 3 || rows[2].Ord != 0 {
		t.Fatalf("recovered=%+v row=%+v", recovered, rows[2])
	}
	if rows[3].Kind != "assistant" || rows[3].Text != "ok" || rows[3].Seq != 3 || rows[3].Ord != 1 {
		t.Fatalf("assistant row=%+v", rows[3])
	}
}

func TestProjectRetryNextAttemptAndExhausted(t *testing.T) {
	events := []Event{
		retryTestEvent(1, "llm/retry", `{"retryId":"r1","turn":1,"step":1,"mode":"normal","retry":1,"maxRetries":2,"delayMs":1000,"failure":{"code":"SERVER","message":"502"}}`),
		retryTestEvent(2, "llm/retry-started", `{"retryId":"r1","turn":1,"step":1,"retry":1}`),
		retryTestEvent(3, "llm/retry", `{"retryId":"r1","turn":1,"step":1,"mode":"normal","retry":2,"maxRetries":2,"delayMs":2000,"failure":{"code":"SERVER","message":"503","providerCode":"overloaded"}}`),
		retryTestEvent(4, "llm/retry-started", `{"retryId":"r1","turn":1,"step":1,"retry":2}`),
		retryTestEvent(5, "step/end", `{"turn":1,"step":1}`),
		retryTestEvent(6, "turn/end", `{"turn":1,"reason":{"kind":"error","error":{"message":"still down","code":"SERVER","providerCode":"provider_down"}}}`),
	}
	rows := Project(events)
	if len(rows) != 6 {
		t.Fatalf("rows=%d kinds=%v want 6", len(rows), kindsOf(rows))
	}
	assertUniqueSeqOrd(t, rows)
	requireRetryRow(t, rows[0], RetryWaiting, 1, 2, "normal")
	requireRetryRow(t, rows[1], RetryRetrying, 1, 2, "normal")
	waiting2 := requireRetryRow(t, rows[2], RetryWaiting, 2, 2, "normal")
	if rows[2].Ref != rows[0].Ref || waiting2.DelayMs != 2000 || waiting2.Failure == nil ||
		waiting2.Failure.Message != "503" || waiting2.Failure.ProviderCode != "overloaded" {
		t.Fatalf("second waiting=%+v ref=%q", waiting2, rows[2].Ref)
	}
	requireRetryRow(t, rows[3], RetryRetrying, 2, 2, "normal")
	exhausted := requireRetryRow(t, rows[4], RetryExhausted, 2, 2, "normal")
	if rows[4].Seq != 6 || rows[4].Ord != 0 || rows[4].Ref != rows[0].Ref {
		t.Fatalf("exhausted row=%+v", rows[4])
	}
	if exhausted.Failure == nil || exhausted.Failure.Code != "SERVER" || exhausted.Failure.Message != "still down" ||
		exhausted.Failure.ProviderCode != "provider_down" {
		t.Fatalf("exhausted failure=%+v", exhausted.Failure)
	}
	if rows[5].Kind != "error" || rows[5].Seq != 6 || rows[5].Ord != 1 {
		t.Fatalf("turn error row=%+v", rows[5])
	}
}

func TestProjectRetryAlwaysAndNonExhaustedFailure(t *testing.T) {
	t.Run("always has no budget and fails", func(t *testing.T) {
		events := []Event{
			retryTestEvent(1, "llm/retry", `{"retryId":"r-always","turn":2,"step":1,"mode":"always","retry":1,"delayMs":250,"failure":{"code":"RATE","message":"slow"}}`),
			retryTestEvent(2, "llm/retry-started", `{"retryId":"r-always","turn":2,"step":1,"retry":1}`),
			retryTestEvent(3, "turn/end", `{"turn":2,"reason":{"kind":"error","error":{"message":"auth","code":"AUTH"}}}`),
		}
		rows := Project(events)
		if len(rows) != 4 {
			t.Fatalf("rows=%d kinds=%v want retry, retrying, failed, error", len(rows), kindsOf(rows))
		}
		failed := requireRetryRow(t, rows[2], RetryFailed, 1, 0, "always")
		if failed.Failure == nil || failed.Failure.Code != "AUTH" || failed.Failure.Message != "auth" || failed.Failure.ProviderCode != "" {
			t.Fatalf("failed failure=%+v", failed.Failure)
		}
		if rows[3].Kind != "error" {
			t.Fatalf("last row=%+v", rows[3])
		}
	})

	t.Run("normal budget left fails without exhaustion", func(t *testing.T) {
		events := []Event{
			retryTestEvent(1, "llm/retry", `{"retryId":"r2","turn":1,"step":1,"mode":"normal","retry":2,"maxRetries":3,"delayMs":10,"failure":{"code":"SERVER","message":"502"}}`),
			retryTestEvent(2, "llm/retry-started", `{"retryId":"r2","turn":1,"step":1,"retry":2}`),
			retryTestEvent(3, "turn/end", `{"turn":1,"reason":{"kind":"error","message":"nope","code":"NOPE"}}`),
		}
		rows := Project(events)
		if len(rows) != 4 {
			t.Fatalf("rows=%d kinds=%v want 4", len(rows), kindsOf(rows))
		}
		requireRetryRow(t, rows[2], RetryFailed, 2, 3, "normal")
	})
}

func TestProjectRetryCancelledWhenWaitingCloses(t *testing.T) {
	events := []Event{
		retryTestEvent(1, "llm/retry", `{"retryId":"r-cancel","turn":1,"step":1,"mode":"normal","retry":1,"maxRetries":2,"delayMs":100,"failure":{"code":"SERVER","message":"502"}}`),
		retryTestEvent(2, "step/end", `{"turn":1,"step":1}`),
		retryTestEvent(3, "turn/end", `{"turn":1,"reason":{"kind":"error","error":{"message":"after cancel","code":"SERVER"}}}`),
	}
	rows := Project(events)
	if len(rows) != 3 {
		t.Fatalf("rows=%d kinds=%v want waiting, cancelled, error", len(rows), kindsOf(rows))
	}
	assertUniqueSeqOrd(t, rows)
	cancelled := requireRetryRow(t, rows[1], RetryCancelled, 1, 2, "normal")
	if cancelled.Failure == nil || cancelled.Failure.Message != "502" || rows[1].Ref != rows[0].Ref || rows[1].Seq != 2 {
		t.Fatalf("cancelled=%+v row=%+v", cancelled, rows[1])
	}
	if rows[2].Kind != "error" {
		t.Fatalf("turn error row=%+v", rows[2])
	}
}

func TestProjectRetryGroupKeyIncludesStepAndTurn(t *testing.T) {
	events := []Event{
		retryTestEvent(1, "llm/retry", `{"retryId":"shared","turn":1,"step":1,"mode":"normal","retry":1,"maxRetries":2,"delayMs":10,"failure":{"code":"SERVER","message":"a"}}`),
		retryTestEvent(2, "step/end", `{"turn":1,"step":1}`),
		retryTestEvent(3, "llm/retry", `{"retryId":"shared","turn":1,"step":2,"mode":"normal","retry":1,"maxRetries":2,"delayMs":10,"failure":{"code":"SERVER","message":"b"}}`),
		retryTestEvent(4, "step/end", `{"turn":1,"step":2}`),
		retryTestEvent(5, "llm/retry", `{"retryId":"shared","turn":2,"step":1,"mode":"normal","retry":1,"maxRetries":2,"delayMs":10,"failure":{"code":"SERVER","message":"c"}}`),
		retryTestEvent(6, "turn/end", `{"turn":2,"reason":{"kind":"completed"}}`),
	}
	rows := Project(events)
	if len(rows) != 6 {
		t.Fatalf("rows=%d kinds=%v want 6", len(rows), kindsOf(rows))
	}
	refs := []string{}
	for _, seq := range []int64{1, 2, 3, 4, 5, 6} {
		for _, row := range rows {
			if row.Seq == seq && row.Kind == KindRetry {
				refs = append(refs, row.Ref)
			}
		}
	}
	if len(refs) != 6 {
		t.Fatalf("retry rows refs=%v", refs)
	}
	for i, ref := range refs {
		if ref == "" {
			t.Fatalf("refs[%d] empty", i)
		}
		for j := 0; j < i; j++ {
			if i%2 == 0 && refs[i] == refs[j] {
				t.Fatalf("groups across step/turn collapsed: %v", refs)
			}
		}
	}
	requireRetryRow(t, rows[1], RetryCancelled, 1, 2, "normal")
	requireRetryRow(t, rows[3], RetryCancelled, 1, 2, "normal")
	requireRetryRow(t, rows[5], RetryCancelled, 1, 2, "normal")
}

func TestProjectRetryDoesNotRecoverAfterStepClosed(t *testing.T) {
	events := []Event{
		retryTestEvent(1, "llm/retry", `{"retryId":"r-closed","turn":1,"step":1,"mode":"normal","retry":1,"maxRetries":2,"delayMs":10,"failure":{"code":"SERVER","message":"502"}}`),
		retryTestEvent(2, "llm/retry-started", `{"retryId":"r-closed","turn":1,"step":1,"retry":1}`),
		retryTestEvent(3, "step/end", `{"turn":1,"step":1}`),
		retryTestEvent(4, "assistant/message", `{"message":{"content":[{"type":"text","text":"late"}]}}`),
		retryTestEvent(5, "turn/end", `{"turn":1,"reason":{"kind":"completed"}}`),
	}
	rows := Project(events)
	if len(rows) != 3 || rows[2].Kind != "assistant" {
		t.Fatalf("rows=%d kinds=%v want awaiting, retrying, assistant (no recovered)", len(rows), kindsOf(rows))
	}
	if rows[0].Retry == nil || rows[1].Retry == nil || rows[0].Retry.State != RetryWaiting || rows[1].Retry.State != RetryRetrying {
		t.Fatalf("rows=%+v", rows)
	}
}

func TestProjectRetryStartedWithoutScheduledProjectsRetrying(t *testing.T) {
	events := []Event{
		retryTestEvent(1, "llm/retry-started", `{"retryId":"solo","turn":1,"step":1,"retry":2}`),
	}
	rows := Project(events)
	if len(rows) != 1 {
		t.Fatalf("rows=%+v", rows)
	}
	retry := requireRetryRow(t, rows[0], RetryRetrying, 2, 0, "")
	if rows[0].Ref == "" || retry.StartedAt != 101 {
		t.Fatalf("started row=%+v retry=%+v", rows[0], retry)
	}
}

func TestViewTailRetryProjectionMatchesStoreView(t *testing.T) {
	resetInspectBodies()
	ResetInspectCache()
	resetViewTails()
	root := t.TempDir()
	const id = "s-retry-tail-match"
	body := header(id) +
		row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`) +
		row("llm/retry", 1, `{"retryId":"r-tail","turn":1,"step":1,"mode":"normal","retry":1,"maxRetries":2,"delayMs":100,"failure":{"code":"SERVER","message":"502"}}`) +
		row("llm/retry-started", 2, `{"retryId":"r-tail","turn":1,"step":1,"retry":1}`) +
		row("assistant/message", 3, `{"message":{"content":[{"type":"text","text":"done"}]}}`)
	put(t, root, id, "session.v3.jsonl", body)
	store := Store{Root: root}
	tail, err := store.ViewTail(id, 50)
	if err != nil {
		t.Fatal(err)
	}
	full, err := store.View(id)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tail.Rows, full.Rows) {
		t.Fatalf("incremental retry projection drifted:\ntail=%s\nfull=%s", mustJSON(tail.Rows), mustJSON(full.Rows))
	}
	retryRows := 0
	for _, row := range tail.Rows {
		if row.Kind != KindRetry || row.Retry == nil {
			continue
		}
		retryRows++
	}
	if retryRows != 3 || !strings.Contains(string(mustJSON(tail.Rows)), `"state":"recovered"`) {
		t.Fatalf("retry rows=%d rows=%s", retryRows, mustJSON(tail.Rows))
	}
}
