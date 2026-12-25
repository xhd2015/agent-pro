package journal

import (
	"os"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestJournalRoundTripOnDiskSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	store := Open(dir)
	progress := sessiondata.SessionTransferProgress{
		OperationID: "op-1",
		SourceID:    "dsh-go",
		Kind:        sessiondata.SessionTransferImport,
		State:       sessiondata.SessionTransferSucceeded,
		Phase:       sessiondata.SessionTransferSettled,
		SessionID:   "session-new",
		Cwd:         "/tmp/target",
		BytesDone:   10,
		BytesTotal:  10,
		Attempts:    1,
		UpdatedAt:   1700000000000,
	}
	entry := Entry{
		Progress: progress,
		Import:   &sessiondata.SessionImportResult{SessionID: "session-new", Cwd: "/tmp/target"},
	}
	if err := store.Put("dsh-go", "op-1", entry); err != nil {
		t.Fatalf("Put: %v", err)
	}
	// A second store over the same directory reads what the first persisted.
	again := Open(dir)
	got, ok := again.Get("dsh-go", "op-1")
	if !ok {
		t.Fatal("entry missing after reopen")
	}
	if got.Progress != progress || got.Import == nil || got.Import.SessionID != "session-new" || got.Import.Cwd != "/tmp/target" {
		t.Fatalf("entry = %+v", got)
	}
	if _, ok := again.Get("other-source", "op-1"); ok {
		t.Fatal("entry answered for another source")
	}
	if _, ok := again.Get("dsh-go", "op-missing"); ok {
		t.Fatal("missing entry reported found")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Only the published entry file remains; no temp files are left behind.
	if len(entries) != 1 || entries[0].Name() == "" {
		t.Fatalf("dir entries = %v", entries)
	}
}

func TestJournalMemoryModeAndHostileOperationIDs(t *testing.T) {
	store := Open("")
	if err := store.Put("dsh-go", "op-1", Entry{Progress: sessiondata.SessionTransferProgress{OperationID: "op-1", State: sessiondata.SessionTransferRunning}}); err != nil {
		t.Fatal(err)
	}
	if entry, ok := store.Get("dsh-go", "op-1"); !ok || entry.Progress.State != sessiondata.SessionTransferRunning {
		t.Fatalf("memory entry = %+v, %v", entry, ok)
	}
	if err := store.Put("dsh-go", "", Entry{}); err == nil {
		t.Fatal("empty operation id accepted")
	}

	dir := t.TempDir()
	onDisk := Open(dir)
	for _, op := range []string{"a/b", "..", "op with space", "操作-1"} {
		entry := Entry{Progress: sessiondata.SessionTransferProgress{OperationID: op, SourceID: "dsh-go", State: sessiondata.SessionTransferRunning}}
		if err := onDisk.Put("dsh-go", op, entry); err != nil {
			t.Fatalf("Put(%q): %v", op, err)
		}
		got, ok := Open(dir).Get("dsh-go", op)
		if !ok || got.Progress.OperationID != op {
			t.Fatalf("Get(%q) = %+v, %v", op, got, ok)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("hostile operation ids collided or escaped: %v", entries)
	}
}
