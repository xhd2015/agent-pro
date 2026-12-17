package adapter

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A picture a message attached by path is a file on this host: the read answers
// its bytes, and a path that is gone is "no picture" rather than a failure.
func TestCodexImageReadsAPathTheMessageNamed(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := shortHome(t)
	file := filepath.Join(home, "shot.png")
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	if err := os.WriteFile(file, png, 0o644); err != nil {
		t.Fatal(err)
	}
	startFakeHistory(t, home, &fakeHistory{items: []string{
		`{"type":"userMessage","id":"u1","content":[{"type":"localImage","path":"` + file + `"},{"type":"text","text":"看图"}]}`,
	}})
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	blob, mime, ok, err := a.(sessionadapter.MediaReader).Image("thread-1", "u1", 0)
	if err != nil || !ok {
		t.Fatalf("image ok=%v err=%v", ok, err)
	}
	if mime != "image/png" || len(blob) != len(png) {
		t.Fatalf("image = %q %d bytes", mime, len(blob))
	}
	// The message names one picture; a second index has nothing to answer.
	if _, _, ok, _ := a.(sessionadapter.MediaReader).Image("thread-1", "u1", 1); ok {
		t.Fatal("a second image was served")
	}
	// A path that no longer exists is not a picture this read can give.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := a.(sessionadapter.MediaReader).Image("thread-1", "u1", 0); ok {
		t.Fatal("a missing file was served")
	}
	_ = context.Background()
}
