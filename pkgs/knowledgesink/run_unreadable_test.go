package knowledgesink

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/pkgs/agentrunapi"
)

// A manual run over an unreadable source may still hand the session dir to the
// agent, but it must not write any cursor: a position it could not verify must
// never be recorded (and never fall back to the old timestamp heuristic).
func TestRun_UnreadableSourceDoesNotAdvanceCursor(t *testing.T) {
	state := t.TempDir()
	hub := filepath.Join(t.TempDir(), "hub")
	if err := os.MkdirAll(hub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hub, "SINK.md"), []byte("# sink\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sessionDir := SessionDir(state, "m1")
	sinkAt := "2026-12-09T11:55:00+08:00"
	old := &SourceBoundary{Records: 3, Bytes: 120, PrefixMD5: "abc123", At: sinkAt}
	if err := WriteManifest(sessionDir, &Manifest{
		Version:                        1,
		MarcusSessionID:                "m1",
		Status:                         statusIdle,
		LastSinkAt:                     sinkAt,
		LastSinkIndex:                  0,
		NextSinkIndex:                  1,
		LastSinkBoundary:               old,
		LastCheckedBoundary:            old,
		LastSinkMaxMessageTimestamp:    sinkAt,
		LastCheckedMaxMessageTimestamp: sinkAt,
	}); err != nil {
		t.Fatal(err)
	}

	res, err := Run(context.Background(), Opts{
		StateDir:            state,
		HubDir:              hub,
		SessionID:           "m1",
		Mode:                ModeHeadless,
		CreateMR:            true,
		ResolveFn:           func(string) (string, string, error) { return "codex-tty", "c1", nil },
		ResolveSessionDirFn: func(string, string) (string, error) { return t.TempDir(), nil },
		SourceSnapshotFn: func(string, string) (*SourceSnapshot, error) {
			return nil, errors.New("permission denied")
		},
		AgentFn: func(_ context.Context, _ agentrunapi.RunOpts, _ string) (string, error) {
			body := []byte(`{"has_new_knowledges":false,"skip_reason":"no_new"}`)
			return "", os.WriteFile(resultJSONAbsPath(sessionDir, 1), body, 0o644)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || !res.OK {
		t.Fatalf("manual run should proceed: %+v", res)
	}
	if res.Scope == nil || !res.Scope.FullReplay || res.Scope.Reason != "source-unreadable" {
		t.Fatalf("want a full replay scope, got %+v", res.Scope)
	}
	if !strings.Contains(res.Warning, "source unavailable") {
		t.Fatalf("warning must name the unreadable source: %q", res.Warning)
	}
	if res.CursorAdvanced {
		t.Fatal("an unverified source must not report a cursor advance")
	}

	m, err := LoadManifest(sessionDir)
	if err != nil || m == nil {
		t.Fatalf("manifest: %v %v", m, err)
	}
	if m.LastCheckedBoundary == nil || m.LastCheckedBoundary.Records != old.Records || m.LastCheckedBoundary.Bytes != old.Bytes {
		t.Fatalf("checked boundary must be untouched: %+v", m.LastCheckedBoundary)
	}
	if m.LastSinkBoundary == nil || m.LastSinkBoundary.Records != old.Records {
		t.Fatalf("sunk boundary must be untouched: %+v", m.LastSinkBoundary)
	}
	if m.LastCheckedMaxMessageTimestamp != sinkAt || m.LastSinkMaxMessageTimestamp != sinkAt {
		t.Fatalf("timestamps must be untouched: checked=%q sunk=%q", m.LastCheckedMaxMessageTimestamp, m.LastSinkMaxMessageTimestamp)
	}
	if m.Status == statusRunning {
		t.Fatal("manifest must not be left running")
	}
	_ = time.Now
}
