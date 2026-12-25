package adapter

import (
	"context"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestDSHAdapterTranscriptProjectsRetryRecords(t *testing.T) {
	home := t.TempDir()
	const id = "s-retry-transcript"
	rows := []string{
		`{"type":"user/message","seq":0,"time":100,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"llm/retry","seq":1,"time":101,"data":{"retryId":"r-adapter","turn":1,"step":1,"provider":"p","mode":"normal","policyKey":"k","retry":1,"maxRetries":2,"delayMs":1500,"failure":{"code":"SERVER","message":"502 bad gateway","providerCode":"upstream_error"}}}`,
		`{"type":"llm/retry-started","seq":2,"time":102,"data":{"retryId":"r-adapter","turn":1,"step":1,"retry":1}}`,
		`{"type":"assistant/message","seq":3,"time":103,"data":{"message":{"content":[{"type":"text","text":"recovered"}]}}}`,
	}
	writeDSHLogForTranscript(t, home, id, rows...)

	for _, sourceID := range []string{"dsh-go", "dsh"} {
		t.Run(sourceID, func(t *testing.T) {
			a, err := NewFactory().Open(sessiondata.Source{ID: sourceID, Runner: RunnerKind, Home: home})
			if err != nil {
				t.Fatal(err)
			}
			reader, ok := a.(sessionadapter.TranscriptReader)
			if !ok {
				t.Fatal("DSH adapter has no Transcript")
			}
			page, err := reader.Transcript(context.Background(), id, sessiondata.Query{
				Direction: sessiondata.Backward, Limit: 50, IncludeTools: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			var retries []sessiondata.Message
			var assistant *sessiondata.Message
			for i := range page.Rows {
				row := page.Rows[i]
				if row.Kind == sessiondata.KindRetry {
					retries = append(retries, row)
				}
				if row.Kind == "assistant" && row.Text == "recovered" {
					assistant = &page.Rows[i]
				}
			}
			if len(retries) != 3 {
				t.Fatalf("retry rows=%d all=%+v", len(retries), page.Rows)
			}
			ref := retries[0].Ref
			if ref == "" {
				t.Fatalf("retry row has no ref: %+v", retries[0])
			}
			wantStates := []string{sessiondata.RetryWaiting, sessiondata.RetryRetrying, sessiondata.RetryRecovered}
			for i, want := range wantStates {
				row := retries[i]
				if row.Ref != ref || row.Retry == nil || row.Retry.State != want {
					t.Fatalf("retry[%d]=%+v want state=%q", i, row, want)
				}
				if row.Retry.Attempt != 1 || row.Retry.MaxRetries != 2 || row.Retry.Mode != "normal" ||
					row.Retry.DelayMs != 1500 {
					t.Fatalf("retry[%d] payload=%+v", i, row.Retry)
				}
				if row.Retry.Failure == nil || row.Retry.Failure.Code != "SERVER" ||
					row.Retry.Failure.Message != "502 bad gateway" ||
					row.Retry.Failure.ProviderCode != "upstream_error" {
					t.Fatalf("retry[%d] failure=%+v", i, row.Retry.Failure)
				}
			}
			if assistant == nil || assistant.Retry != nil {
				t.Fatalf("assistant=%+v", assistant)
			}
			recovered := retries[2]
			if recovered.Seq != assistant.Seq || recovered.ID == "" || assistant.ID == "" || recovered.ID == assistant.ID {
				t.Fatalf("recovered=%+v assistant=%+v, want distinct IDs at one seq", recovered, assistant)
			}
		})
	}
}
