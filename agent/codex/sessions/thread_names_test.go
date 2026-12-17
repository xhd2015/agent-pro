package sessions

import (
	"os"
	"path/filepath"
	"testing"
)

func TestThreadNamesReadsTheIndexLastLineWins(t *testing.T) {
	home := t.TempDir()
	body := `{"id":"a","thread_name":"first"}` + "\n" +
		`not json` + "\n" +
		`{"id":"a","thread_name":"  second  "}` + "\n" +
		`{"id":"","thread_name":"no id"}` + "\n" +
		`{"id":"c","thread_name":""}` + "\n"
	if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	names := ThreadNames(home)
	if len(names) != 1 || names["a"] != "second" {
		t.Fatalf("names=%v", names)
	}
	// A home with no index has no names; that is not a failure.
	if got := ThreadNames(t.TempDir()); len(got) != 0 {
		t.Fatalf("empty home names=%v", got)
	}
}
