package adapter

import (
	"path/filepath"
	"strings"
)

// RolloutPathThread answers the thread id a rollout file names.
//
// A rollout is sessions/YYYY/MM/DD/rollout-<timestamp>-<threadID>.jsonl, so the
// id is the last dash-separated segment of the stem. It is exported for the
// create watch a caller may run over the same layout.
func RolloutPathThread(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if !strings.HasPrefix(base, "rollout-") {
		return ""
	}
	if i := strings.LastIndex(base, "-"); i >= 0 && i+1 < len(base) {
		return base[i+1:]
	}
	return ""
}
