package sessions

import (
	"encoding/json"
	"testing"
)

const encryptedReasoningRow = `{"timestamp":"2026-12-08T10:00:00Z","type":"response_item","payload":{"type":"reasoning","summary":[],"content":null,"encrypted_content":"gAAAAABp7zIcbjjLWGhDURcO"}}`

// A reasoning row from a provider that returns no readable summary: an empty
// summary, a null content and an opaque encrypted state. The translation has to
// keep the event and say why it has no text, instead of returning EventOther and
// losing it.
func TestTranslateReasoningKeepsEncryptedBlocks(t *testing.T) {
	typ, _, payload, ok := TranslateRow([]byte(encryptedReasoningRow))
	if !ok || typ != EventReasoning {
		t.Fatalf("type=%q ok=%v", typ, ok)
	}
	var data struct {
		Text      string `json:"text"`
		Encrypted bool   `json:"encrypted"`
		Bytes     int    `json:"bytes"`
	}
	if err := json.Unmarshal(payload, &data); err != nil {
		t.Fatal(err)
	}
	if !data.Encrypted {
		t.Fatalf("encrypted must be true: %s", payload)
	}
	if data.Text != "" {
		t.Fatalf("a withheld block must not carry text: %q", data.Text)
	}
	if data.Bytes == 0 {
		t.Fatalf("bytes should report the ciphertext length: %s", payload)
	}
}

// A reasoning row that does carry text reports encrypted:false, so the reader can
// tell a plain block from a withheld one.
func TestTranslateReasoningReportsPlainText(t *testing.T) {
	row := `{"timestamp":"2026-12-08T10:00:00Z","type":"response_item","payload":{"type":"reasoning","summary":[{"type":"text","text":"checking the batch id"}],"content":null}}`
	typ, _, payload, ok := TranslateRow([]byte(row))
	if !ok || typ != EventReasoning {
		t.Fatalf("type=%q ok=%v", typ, ok)
	}
	var data struct {
		Text      string `json:"text"`
		Encrypted bool   `json:"encrypted"`
	}
	if err := json.Unmarshal(payload, &data); err != nil {
		t.Fatal(err)
	}
	if data.Encrypted || data.Text != "checking the batch id" {
		t.Fatalf("payload=%s", payload)
	}
}

// The summary array is the shape every sampled rollout uses. Declaring it as a
// string made json.Unmarshal fail for the whole payload, which is why the branch
// could never read anything at all.
func TestResponseItemPayloadReadsSummaryArray(t *testing.T) {
	var p responseItemPayload
	row := `{"type":"reasoning","summary":[{"type":"text","text":"a"}],"content":null}`
	if err := json.Unmarshal([]byte(row), &p); err != nil {
		t.Fatalf("the array shape must decode: %v", err)
	}
	blocks := summaryBlocks(p.Summary)
	if len(blocks) != 1 || blocks[0].Text != "a" {
		t.Fatalf("blocks=%+v", blocks)
	}
}

// turn_context carries the model and cwd a row otherwise lacks entirely. It maps
// onto the neutral type the model fold already watches.
func TestTranslateTurnContextCarriesModelAndCwd(t *testing.T) {
	row := `{"timestamp":"2026-12-08T10:00:00Z","type":"turn_context","payload":{"model":"gpt-5.5","effort":"xhigh","cwd":"/w/cashout"}}`
	typ, _, payload, ok := TranslateRow([]byte(row))
	if !ok || typ != EventTurnContext {
		t.Fatalf("type=%q ok=%v", typ, ok)
	}
	var data struct {
		Header struct {
			Config struct {
				Model           string `json:"model"`
				ReasoningEffort string `json:"reasoningEffort"`
			} `json:"config"`
			CWD string `json:"cwd"`
		} `json:"header"`
	}
	if err := json.Unmarshal(payload, &data); err != nil {
		t.Fatal(err)
	}
	if data.Header.Config.Model != "gpt-5.5" || data.Header.Config.ReasoningEffort != "xhigh" || data.Header.CWD != "/w/cashout" {
		t.Fatalf("payload=%s", payload)
	}
}

// A reader taking turns back leaves a boundary. Nothing else in the transcript
// says the following turns are a retelling.
func TestTranslateThreadRolledBack(t *testing.T) {
	row := `{"timestamp":"2026-12-08T10:00:00Z","type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":1}}`
	typ, _, payload, ok := TranslateRow([]byte(row))
	if !ok || typ != EventTurnRollback {
		t.Fatalf("type=%q ok=%v", typ, ok)
	}
	var data struct {
		Turns int64 `json:"turns"`
	}
	if err := json.Unmarshal(payload, &data); err != nil {
		t.Fatal(err)
	}
	if data.Turns != 1 {
		t.Fatalf("turns=%d", data.Turns)
	}
}
