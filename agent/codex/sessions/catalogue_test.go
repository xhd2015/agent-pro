package sessions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeRollout writes one rollout in the layout a real home uses:
// sessions/YYYY/MM/DD/rollout-<stamp>-<id>.jsonl.
func writeCatalogueRollout(t *testing.T, home, id, title string, at time.Time) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ts := at.UTC().Format(time.RFC3339Nano)
	rows := []map[string]any{
		{"timestamp": ts, "type": "session_meta",
			"payload": map[string]any{"id": id, "timestamp": ts, "cwd": "/tmp/" + id}},
		{"timestamp": ts, "type": "event_msg",
			"payload": map[string]any{"type": "thread_name_updated", "thread_name": title}},
	}
	body := ""
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		body += string(raw) + "\n"
	}
	path := filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A listing and a lookup are one catalogue: the second reading of either reads no
// file, and neither walks the date tree again.
func TestScanRolloutsAndFindShareOneCatalogue(t *testing.T) {
	ResetRolloutCatalogue()
	home := t.TempDir()
	now := time.Now()
	id := "01a23ace-bb2c-7010-ae20-85fd0e54d5f3"
	path := writeCatalogueRollout(t, home, id, "catalogue one", now)

	rollouts, err := ScanRollouts(home)
	if err != nil || len(rollouts) != 1 {
		t.Fatalf("rollouts = %+v err=%v", rollouts, err)
	}
	if rollouts[0].ID != id || rollouts[0].Path != path {
		t.Fatalf("rollout = %+v, want id/path from the header", rollouts[0])
	}
	if rollouts[0].CWD != "/tmp/"+id {
		t.Fatalf("the header was not carried into the catalogue: %+v", rollouts[0])
	}

	// The same id, answered by the path index rather than a glob of the tree.
	found, err := Find(home, id)
	if err != nil || found != path {
		t.Fatalf("Find = %q err=%v, want %q", found, err, path)
	}
	if _, err := Find(home, "019d0000-0000-7000-8000-00000000dead"); err == nil {
		t.Fatal("an unknown id was answered")
	}
}

// A rollout that arrives later is listed on the next look, without a full re-walk
// of the directories that did not change.
func TestCatalogueSeesARolloutWrittenLater(t *testing.T) {
	ResetRolloutCatalogue()
	home := t.TempDir()
	first := time.Now().Add(-48 * time.Hour)
	oldID := "01a23ace-bb2c-7010-ae20-85fd0e540001"
	writeCatalogueRollout(t, home, oldID, "older", first)
	if _, err := ScanRollouts(home); err != nil {
		t.Fatal(err)
	}

	newID := "01a23ace-bb2c-7010-ae20-85fd0e540002"
	writeCatalogueRollout(t, home, newID, "newer", time.Now())
	rollouts, err := ScanRollouts(home)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, rollout := range rollouts {
		seen[rollout.ID] = true
	}
	if !seen[newID] || !seen[oldID] {
		t.Fatalf("rollouts = %+v, want both", rollouts)
	}
	if _, err := Find(home, newID); err != nil {
		t.Fatalf("a rollout written after the first look is not findable: %v", err)
	}
}

// A deleted rollout leaves both the listing and the lookup.
func TestCatalogueDropsADeletedRollout(t *testing.T) {
	ResetRolloutCatalogue()
	home := t.TempDir()
	id := "01a23ace-bb2c-7010-ae20-85fd0e540003"
	path := writeCatalogueRollout(t, home, id, "gone soon", time.Now())
	if _, err := ScanRollouts(home); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	rollouts, err := ScanRollouts(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(rollouts) != 0 {
		t.Fatalf("a deleted rollout is still listed: %+v", rollouts)
	}
	if _, err := Find(home, id); err == nil {
		t.Fatal("a deleted rollout is still findable")
	}
}

// A home that does not exist is an empty listing, not an error.
func TestCatalogueOnAMissingHome(t *testing.T) {
	ResetRolloutCatalogue()
	rollouts, err := ScanRollouts(filepath.Join(t.TempDir(), "not-a-home"))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(rollouts) != 0 {
		t.Fatalf("rollouts = %+v", rollouts)
	}
}

// The sweep exists to find a rollout no index names: it must read the newest
// day directories and nothing older, and it must answer newest-first.
func TestScanRecentRolloutsReadsOnlyTheNewestDays(t *testing.T) {
	home := t.TempDir()
	old := writeCatalogueRollout(t, home, "019dce5b-74dd-7e81-9dff-000000000001", "old", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	mid := writeCatalogueRollout(t, home, "019dce5b-74dd-7e81-9dff-000000000002", "mid", time.Date(2026, 3, 4, 3, 4, 5, 0, time.UTC))
	newest := writeCatalogueRollout(t, home, "019dce5b-74dd-7e81-9dff-000000000003", "newest", time.Date(2026, 5, 6, 3, 4, 5, 0, time.UTC))

	rows, err := ScanRecentRollouts(home, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "019dce5b-74dd-7e81-9dff-000000000003" {
		t.Fatalf("days=1 rows = %+v, want only the newest day", rows)
	}
	if rows[0].Path != newest {
		t.Fatalf("path = %q, want %q", rows[0].Path, newest)
	}

	all, err := ScanRecentRollouts(home, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("days=3 rows = %d, want 3", len(all))
	}
	if all[0].UpdatedAt < all[1].UpdatedAt || all[1].UpdatedAt < all[2].UpdatedAt {
		t.Fatalf("not newest-first: %+v", all)
	}
	seen := map[string]bool{}
	for _, row := range all {
		seen[row.Path] = true
	}
	for _, path := range []string{old, mid, newest} {
		if !seen[path] {
			t.Fatalf("missing %q from the three-day sweep", path)
		}
	}
}
