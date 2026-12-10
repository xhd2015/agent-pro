package knowledgesink

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/pkgs/agentrunapi"
)

// manualRerunFixture is a frozen codex source that has already been sunk: the
// manifest carries matching checked and sunk boundaries at the snapshot.
func manualRerunFixture(t *testing.T) (stateDir, hubDir, sessionDir, rollout string, b *SourceBoundary) {
	t.Helper()
	stateDir = t.TempDir()
	hubDir = filepath.Join(t.TempDir(), "hub")
	if err := os.MkdirAll(hubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hubDir, "SINK.md"), []byte("# sink\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rollout = filepath.Join(t.TempDir(), "rollout.jsonl")
	writeRollout(t, rollout, records(3, 0), true)
	snap := mustSnapshot(t, rollout)
	b = snap.Boundary()

	sessionDir = SessionDir(stateDir, "m1")
	if err := WriteManifest(sessionDir, &Manifest{
		Version:                        1,
		MarcusSessionID:                "m1",
		Status:                         statusIdle,
		LastSinkAt:                     FormatTime(time.Now()),
		LastSinkIndex:                  0,
		NextSinkIndex:                  1,
		LastSinkBoundary:               b,
		LastCheckedBoundary:            b,
		LastSinkMaxMessageTimestamp:    b.At,
		LastCheckedMaxMessageTimestamp: b.At,
	}); err != nil {
		t.Fatal(err)
	}
	return stateDir, hubDir, sessionDir, rollout, b
}

func manualRerunOpts(stateDir, hubDir, rollout string) Opts {
	return Opts{
		StateDir:            stateDir,
		HubDir:              hubDir,
		SessionID:           "m1",
		Mode:                ModeHeadless,
		CreateMR:            true, // same write mode as the daemon / real CLI
		ResolveFn:           func(string) (string, string, error) { return "codex-tty", "c1", nil },
		ResolveSessionDirFn: func(string, string) (string, error) { return filepath.Dir(rollout), nil },
		SourceSnapshotFn: func(string, string) (*SourceSnapshot, error) {
			return ReadSourceSnapshot(rollout)
		},
		AgentFn: func(_ context.Context, ro agentrunapi.RunOpts, _ string) (string, error) {
			body := []byte(`{"has_new_knowledges":false,"skip_reason":"no_new"}`)
			return "", os.WriteFile(ro.ResultFile, body, 0o644)
		},
	}
}

// A frozen session must stay out of the auto picker, yet an explicit manual run
// (no --allow-running) must succeed twice and report an unchanged cursor.
func TestRun_ManualRerunOnFrozenSession(t *testing.T) {
	stateDir, hubDir, sessionDir, rollout, b := manualRerunFixture(t)
	opts := manualRerunOpts(stateDir, hubDir, rollout)

	// Auto gate first: the session is not pickable.
	now := time.Now()
	view, err := Status(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if view.Sink == nil || view.Sink.State != StateSunk || view.Sink.Enabled {
		t.Fatalf("frozen session must be sunk and disabled: %+v", view.Sink)
	}
	picked, err := PickOldestAutoSinkable(
		[]SessionMeta{{ID: "m1", UpdatedAt: now}},
		now,
		AutoSinkWindow,
		func(string) (*StatusView, error) { return view.Sink, nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	if picked != nil {
		t.Fatalf("frozen session must not be auto-picked: %+v", picked)
	}

	for i := 1; i <= 2; i++ {
		res, rerr := Run(context.Background(), opts)
		if rerr != nil {
			t.Fatalf("run %d: %v", i, rerr)
		}
		if res == nil || !res.OK {
			t.Fatalf("manual run %d must succeed: %+v", i, res)
		}
		if res.CursorAdvanced {
			t.Fatalf("run %d: a frozen session must report an unchanged cursor: %+v", i, res)
		}
		if res.CursorTimestamp != b.At {
			t.Fatalf("run %d cursor=%q want %q", i, res.CursorTimestamp, b.At)
		}
		if res.SourceRecords != 3 || res.SourceBytes != b.Bytes {
			t.Fatalf("run %d snapshot=%d/%d", i, res.SourceRecords, res.SourceBytes)
		}
		if res.Scope == nil || !res.Scope.FullReplay || res.Scope.Reason != "no-new-records" {
			t.Fatalf("run %d scope=%+v", i, res.Scope)
		}
		if res.SkipReason != SkipReasonNoNew {
			t.Fatalf("run %d skip=%q", i, res.SkipReason)
		}

		m, merr := LoadManifest(sessionDir)
		if merr != nil || m == nil {
			t.Fatalf("manifest: %v %v", m, merr)
		}
		if m.LastCheckedBoundary == nil || m.LastCheckedBoundary.Records != b.Records || m.LastCheckedBoundary.Bytes != b.Bytes || m.LastCheckedBoundary.PrefixMD5 != b.PrefixMD5 {
			t.Fatalf("run %d must not move the checked boundary: %+v", i, m.LastCheckedBoundary)
		}
		if m.LastSinkBoundary == nil || m.LastSinkBoundary.Records != b.Records {
			t.Fatalf("run %d must not move the sunk boundary: %+v", i, m.LastSinkBoundary)
		}
	}

	// Still not pickable after the manual re-runs.
	view2, err := Status(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if view2.Sink == nil || view2.Sink.State != StateSunk || view2.Sink.Enabled {
		t.Fatalf("manual re-runs must not make it pickable: %+v", view2.Sink)
	}
}
