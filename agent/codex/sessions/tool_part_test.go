package sessions

import (
	"strings"
	"testing"
	"time"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

func writeToolRollout(t *testing.T, lines ...string) (home, id string) {
	t.Helper()
	home = t.TempDir()
	id = "019d90cc-bc63-7ea0-be7e-9270c519331f"
	meta := `{"timestamp":"2026-12-08T10:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/w/x","model_provider":"openai"}}`
	writeRollout(t, home, id, meta+"\n"+strings.Join(lines, "\n")+"\n")
	return home, id
}

func TestMessagesExecSummaryReadsShellCommand(t *testing.T) {
	home, id := writeToolRollout(t,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"const r = await tools.exec_command({\n  cmd: \"cat a.txt && cat b.txt\",\n  workdir: \"/w/x\"\n});\ntext(r.output);"}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"Script completed\nWall time 0.2 seconds\nOutput:\n"},{"type":"input_text","text":"hello"}]}}`,
	)
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 1 || res.Messages[0].Kind != MessageKindTool || res.Messages[0].Tool != "exec" {
		t.Fatalf("rows=%+v", res.Messages)
	}
	if !strings.Contains(res.Messages[0].Text, "cat a.txt && cat b.txt") {
		t.Fatalf("summary=%q, want the shell command", res.Messages[0].Text)
	}
	if strings.Contains(res.Messages[0].Text, "tools.exec_command") {
		t.Fatalf("summary leaked the JS wrapper: %q", res.Messages[0].Text)
	}
}

func TestMessagesExecSummaryCountsMultipleCommands(t *testing.T) {
	home, id := writeToolRollout(t,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"const a = await tools.exec_command({cmd: \"ls\"}); const b = await tools.exec_command({cmd: \"pwd\"});"}}`,
	)
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages[0].Text != "exec ls +1" {
		t.Fatalf("summary=%q, want exec ls +1", res.Messages[0].Text)
	}
}

func TestToolPartPairsCallAndResult(t *testing.T) {
	home, id := writeToolRollout(t,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"run it"}]}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"const r = await tools.exec_command({cmd: \"echo hi\"});"}}`,
		`{"timestamp":"2026-12-08T10:00:03Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"Script completed\n"},{"type":"input_text","text":"hi\n"}]}}`,
	)
	res, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 2 {
		t.Fatalf("rows=%+v", res.Messages)
	}
	part, err := ToolPart(home, id, 2, dshsessions.ToolPartDefaultCap)
	if err != nil {
		t.Fatal(err)
	}
	if part.State != "ok" || part.CallID != "c1" || part.Tool != "exec" {
		t.Fatalf("part=%+v", part)
	}
	if !strings.Contains(part.Args.Text, "tools.exec_command") || !strings.Contains(part.Args.Text, `cmd: \"echo hi\"`) && !strings.Contains(part.Args.Text, `cmd: "echo hi"`) {
		t.Fatalf("args=%q, want the full JS", part.Args.Text)
	}
	if !strings.Contains(part.Result.Text, "Script completed") || !strings.Contains(part.Result.Text, "hi") {
		t.Fatalf("result=%q", part.Result.Text)
	}
	if part.StartedAt != time.Date(2026, 12, 8, 10, 0, 2, 0, time.UTC).UnixMilli() {
		t.Fatalf("startedAt=%d", part.StartedAt)
	}
	if part.SettledAt != time.Date(2026, 12, 8, 10, 0, 3, 0, time.UTC).UnixMilli() {
		t.Fatalf("settledAt=%d", part.SettledAt)
	}
}

func TestToolPartMarksNonZeroExitAsError(t *testing.T) {
	home, id := writeToolRollout(t,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"const r = await tools.exec_command({cmd: \"false\"});"}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_text","text":"Script completed\nOutput:\n{\"exit_code\":1,\"output\":\"Error: nope\"}"}]}}`,
	)
	part, err := ToolPart(home, id, 1, dshsessions.ToolPartDefaultCap)
	if err != nil {
		t.Fatal(err)
	}
	if part.State != "error" {
		t.Fatalf("state=%q, want error", part.State)
	}
}

func TestToolPartCapsAndRejectsNonToolSeq(t *testing.T) {
	home, id := writeToolRollout(t,
		`{"timestamp":"2026-12-08T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"run it"}]}}`,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"c1","input":"const r = await tools.exec_command({cmd: \"cat big\"});"}}`,
		`{"timestamp":"2026-12-08T10:00:03Z","type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c1","output":"`+strings.Repeat("x", 100)+`"}}`,
	)
	part, err := ToolPart(home, id, 2, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !part.Result.Truncated || len(part.Result.Text) != 10 || part.Result.Bytes != 100 {
		t.Fatalf("result=%+v", part.Result)
	}
	if _, err := ToolPart(home, id, 1, 10); err == nil {
		t.Fatal("a user seq must not answer as a tool call")
	}
}
