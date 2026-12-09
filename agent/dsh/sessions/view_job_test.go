package sessions

import (
	"encoding/json"
	"testing"
)

// A background job belongs to the tool call that started it. Emitting it as its
// own row made one execution read as two, so the registration has to land on the
// tool row the callId points at, and settle there.
func TestProjectJobRidesOnItsToolRow(t *testing.T) {
	got := Project([]Event{
		{Type: "tool/call", Seq: 1, Time: 100, Data: json.RawMessage(
			`{"tool":"bash","callId":"c1","arguments":"{\"command\":\"ls exports/\"}"}`)},
		{Type: "job/registered", Seq: 2, Time: 110, Data: json.RawMessage(
			`{"jobId":"bash-9","kind":"bash","label":"pwd && ls","startedAt":110,"toolCall":{"callId":"c1"}}`)},
		{Type: "job/settled", Seq: 3, Time: 120, Data: json.RawMessage(`{"jobId":"bash-9"}`)},
	})
	if len(got) != 1 {
		t.Fatalf("a job must not add a row: %+v", got)
	}
	row := got[0]
	if row.Kind != TranscriptTool || row.Job == nil {
		t.Fatalf("row=%+v", row)
	}
	if row.Job.ID != "bash-9" || row.Job.Label != "pwd && ls" || row.Job.Kind != "bash" {
		t.Fatalf("job=%+v", row.Job)
	}
	if row.Job.StartedAt != 110 || row.Job.SettledAt != 120 {
		t.Fatalf("job clock=%+v", row.Job)
	}
}

// A registration that names a call this window never saw is not a row of its
// own: an orphan job in the transcript would be a row nothing explains.
func TestProjectJobWithoutItsCallIsNotARow(t *testing.T) {
	got := Project([]Event{
		{Type: "job/registered", Seq: 2, Time: 110, Data: json.RawMessage(
			`{"jobId":"bash-9","label":"pwd","toolCall":{"callId":"gone"}}`)},
	})
	if len(got) != 0 {
		t.Fatalf("rows=%+v", got)
	}
}

// A settled event with no registration leaves the tool row alone rather than
// panicking or inventing a job.
func TestProjectJobSettledWithoutRegistration(t *testing.T) {
	got := Project([]Event{
		{Type: "tool/call", Seq: 1, Time: 100, Data: json.RawMessage(
			`{"tool":"bash","callId":"c1","arguments":"{\"command\":\"ls\"}"}`)},
		{Type: "job/settled", Seq: 3, Time: 120, Data: json.RawMessage(`{"jobId":"unknown"}`)},
	})
	if len(got) != 1 || got[0].Job != nil {
		t.Fatalf("rows=%+v", got)
	}
}
