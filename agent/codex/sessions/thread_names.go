package sessions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// ThreadNames reads the names Codex keeps for its threads.
//
// Codex owns the name: its title generation and a manual rename both write the
// thread store and mirror it into `session_index.jsonl`, one JSON object per
// line (`{"id","thread_name","updated_at"}`), append-only with the latest line
// per id winning. The rollout is not written by a rename, so this file -- not
// the log -- is the answer to "what is this thread called".
//
// A home with no index (an older Codex, or a directory nothing has named in)
// answers an empty map; a malformed line is skipped rather than failing the
// whole read, because one truncated append must not hide every other name.
func ThreadNames(codexHome string) map[string]string {
	path := filepath.Join(strings.TrimSpace(codexHome), "session_index.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	names := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row struct {
			ID         string `json:"id"`
			ThreadName string `json:"thread_name"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		id := strings.TrimSpace(row.ID)
		name := strings.TrimSpace(row.ThreadName)
		if id == "" || name == "" {
			continue
		}
		names[id] = name
	}
	if len(names) == 0 {
		return nil
	}
	return names
}
