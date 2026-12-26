package sessionformat

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func validHeader() Header {
	return Header{Type: "session", Version: 4, ID: "session-1", CreatedAt: 1700000000000, Cwd: "/tmp/project", IsSeeded: true}
}

func TestHeaderEncodeDecodeRoundTrip(t *testing.T) {
	header := validHeader()
	raw, err := EncodeHeader(header)
	if err != nil {
		t.Fatalf("EncodeHeader: %v", err)
	}
	got, err := DecodeHeader(raw)
	if err != nil {
		t.Fatalf("DecodeHeader: %v", err)
	}
	if got.ID != header.ID || got.Cwd != header.Cwd || got.Version != header.Version || !got.IsSeeded {
		t.Fatalf("round-tripped header = %+v", got)
	}
}

func TestDecodeHeaderAcceptsDSHOrigins(t *testing.T) {
	for _, origin := range []string{"subagent", "side", "rewind"} {
		raw, err := EncodeHeader(Header{
			Type: "session", Version: 4, ID: "session-origin", CreatedAt: 1,
			IsSeeded: false, DelegationDepth: 0, Origin: origin,
		})
		if err != nil {
			t.Fatalf("EncodeHeader(%q): %v", origin, err)
		}
		got, err := DecodeHeader(raw)
		if err != nil {
			t.Fatalf("DecodeHeader(%q): %v", origin, err)
		}
		if got.Origin != origin {
			t.Fatalf("origin = %q, want %q", got.Origin, origin)
		}
	}
}

func TestDecodeHeaderRefusesMalformed(t *testing.T) {
	cases := map[string]string{
		"not json":         `{`,
		"wrong type":       `{"type":"event","version":4,"id":"session-1","createdAt":1,"isSeeded":true,"delegationDepth":0}`,
		"missing field":    `{"type":"session","id":"session-1","createdAt":1,"isSeeded":true,"delegationDepth":0}`,
		"unknown field":    `{"type":"session","version":4,"id":"session-1","createdAt":1,"isSeeded":true,"delegationDepth":0,"future":1}`,
		"empty id":         `{"type":"session","version":4,"id":"","createdAt":1,"isSeeded":true,"delegationDepth":0}`,
		"negative created": `{"type":"session","version":4,"id":"session-1","createdAt":-1,"isSeeded":true,"delegationDepth":0}`,
		"relative cwd":     `{"type":"session","version":4,"id":"session-1","createdAt":1,"cwd":"relative","isSeeded":true,"delegationDepth":0}`,
		"bad origin":       `{"type":"session","version":4,"id":"session-1","createdAt":1,"isSeeded":true,"delegationDepth":0,"origin":"other"}`,
	}
	for name, raw := range cases {
		if _, err := DecodeHeader([]byte(raw)); err == nil {
			t.Errorf("%s: decoded without an error", name)
		}
	}
}

func TestDecodeEventEnforcesContiguousSeq(t *testing.T) {
	line := `{"type":"turn/start","seq":3,"time":1,"data":{"turn":1}}`
	event, err := DecodeEvent([]byte(line), 3)
	if err != nil {
		t.Fatalf("DecodeEvent: %v", err)
	}
	if event.Type != EventTurnStart || event.Seq != 3 {
		t.Fatalf("event = %+v", event)
	}
	if _, err := DecodeEvent([]byte(line), 4); err == nil {
		t.Error("non-contiguous seq accepted")
	}
	if _, err := DecodeEvent([]byte(`{"type":"","seq":0,"time":1,"data":{}}`), 0); err == nil {
		t.Error("empty event type accepted")
	}
	if _, err := DecodeEvent([]byte(`{"type":"turn/start","seq":0,"time":1}`), 0); err == nil {
		t.Error("event without data accepted")
	}
	if _, err := DecodeEvent([]byte(`{"type":"turn/start","seq":0,"time":1,"data":{},"x":1}`), 0); err == nil {
		t.Error("unknown envelope field accepted")
	}
}

func TestSurfaceOpWireForms(t *testing.T) {
	if got, _ := json.Marshal(SplitSurface); string(got) != `"append"` {
		t.Errorf("SplitSurface marshals to %s", got)
	}
	replacement := &SurfaceOp{Replace: true, StartSeq: 2, EndSeq: 5}
	raw, _ := json.Marshal(replacement)
	var decoded SurfaceOp
	if err := json.Unmarshal(raw, &decoded); err != nil || !decoded.Replace || decoded.StartSeq != 2 || decoded.EndSeq != 5 {
		t.Fatalf("replace op round trip = %+v, %v", decoded, err)
	}
	var bad SurfaceOp
	if err := json.Unmarshal([]byte(`"prepend"`), &bad); err == nil {
		t.Error("unsupported surfaceOp string accepted")
	}
}

func TestFoldPermission(t *testing.T) {
	event := func(typ string, data map[string]any) Event {
		raw, _ := json.Marshal(data)
		return Event{Type: typ, Data: raw}
	}
	if got := FoldPermission(nil); got.Recorded || got.Preset != DefaultPermission().Preset {
		t.Fatalf("empty fold = %+v", got)
	}
	got := FoldPermission([]Event{event(EventPermissionPreset, map[string]any{"preset": PresetReadOnly})})
	if !got.Recorded || got.Preset != PresetReadOnly || got.Sandbox != SandboxReadOnly || got.Approval != ApprovalAsk {
		t.Fatalf("preset fold = %+v", got)
	}
	// A named preset is a bundle; a later single-knob write keeps the name
	// derived from the knobs (custom) instead of the contradicted name.
	got = FoldPermission([]Event{
		event(EventPermissionPreset, map[string]any{"preset": PresetWorkspaceWrite}),
		event(EventSandboxMode, map[string]any{"mode": SandboxDangerFull}),
	})
	if got.Preset != PresetCustom || got.Sandbox != SandboxDangerFull || got.Approval != ApprovalAsk {
		t.Fatalf("partial fold = %+v", got)
	}
	// Separate writes that match a preset derive its name.
	got = FoldPermission([]Event{
		event(EventSandboxMode, map[string]any{"mode": SandboxDangerFull}),
		event(EventApprovalPolicy, map[string]any{"policy": ApprovalNever}),
	})
	if got.Preset != PresetDangerFull || !got.Recorded {
		t.Fatalf("derived fold = %+v", got)
	}
	for _, preset := range PermissionPresets() {
		if spec, ok := PresetNamed(preset.Name); !ok || spec != preset {
			t.Errorf("PresetNamed(%q) = %+v, %v", preset.Name, spec, ok)
		}
	}
	if _, ok := PresetNamed("unknown"); ok {
		t.Error("unknown preset resolved")
	}
	if DerivePreset(SandboxReadOnly, ApprovalNever) != PresetCustom {
		t.Error("mismatched knobs derived a preset")
	}
}

func TestDecodeLogZstdAndPlainRoundTrip(t *testing.T) {
	headerLine, err := EncodeHeader(validHeader())
	if err != nil {
		t.Fatalf("EncodeHeader: %v", err)
	}
	lines := [][]byte{[]byte(`{"type":"turn/start","seq":0,"time":1,"data":{"turn":1}}`)}
	want := append(append([]byte(nil), headerLine...), '\n')
	want = append(want, append(lines[0], '\n')...)
	for _, encoding := range []string{"zstd", "none"} {
		encoded, err := EncodeLogLines(headerLine, lines, encoding)
		if err != nil {
			t.Fatalf("EncodeLogLines(%s): %v", encoding, err)
		}
		got, err := DecodeLog(encoded, encoding)
		if err != nil {
			t.Fatalf("DecodeLog(%s): %v", encoding, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s round trip differs:\n got %q\nwant %q", encoding, got, want)
		}
	}
	if _, err := EncodeLogLines(headerLine, nil, "gzip"); err == nil {
		t.Error("unsupported encoding accepted")
	}
}

func TestDecodeLogDropsTornTail(t *testing.T) {
	plain := []byte("{\"a\":1}\n{\"b\":2}")
	got, err := DecodeLog(plain, "none")
	if err != nil {
		t.Fatalf("DecodeLog plain: %v", err)
	}
	if string(got) != "{\"a\":1}\n" {
		t.Errorf("committed plain prefix = %q", got)
	}
	if _, err := DecodeLog([]byte("{\"a\":1}"), "none"); !errors.Is(err, ErrTornTail) {
		t.Errorf("plain fragment = %v, want ErrTornTail", err)
	}
	encoded, err := EncodeLogLines([]byte(`{"type":"session"}`), [][]byte{[]byte(`{"type":"x","seq":0}`)}, "zstd")
	if err != nil {
		t.Fatalf("EncodeLogLines: %v", err)
	}
	if got, err := DecodeLog(encoded, "zstd"); err != nil || len(got) == 0 {
		t.Fatalf("complete zstd log = %q, %v", got, err)
	}
	if _, err := DecodeLog(encoded[:len(encoded)-1], "zstd"); err != nil {
		// A truncated final frame leaves the complete prefix; it is not corrupt.
		t.Fatalf("torn final frame: %v", err)
	}
	if _, err := DecodeLog([]byte("not zstd"), "zstd"); err == nil {
		t.Error("corrupt zstd accepted")
	}
}
