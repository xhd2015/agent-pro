package sessiondata

import (
	"encoding/json"
	"testing"
)

func TestCompactionAddressEmpty(t *testing.T) {
	for _, address := range []CompactionAddress{
		{CompactionID: "k1"},
		{SourceCommandID: "c1"},
		{CompactionID: "k1", SourceCommandID: "c1"},
	} {
		if address.Empty() {
			t.Fatalf("address %+v reported empty", address)
		}
	}
	empty := CompactionAddress{}
	if !empty.Empty() {
		t.Fatal("zero address is not empty")
	}
}

func TestMessageCompactionAddressSerializesOmittingEmptyParts(t *testing.T) {
	msg := Message{
		ID:         "k1",
		Kind:       "command",
		Compaction: &CompactionAddress{CompactionID: "k1"},
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Compaction map[string]string `json:"compaction"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Compaction["compactionId"] != "k1" {
		t.Fatalf("compaction = %+v", decoded.Compaction)
	}
	if _, ok := decoded.Compaction["sourceCommandId"]; ok {
		t.Fatalf("empty source command id was serialized: %+v", decoded.Compaction)
	}
}
