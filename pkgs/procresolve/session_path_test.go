package procresolve

import (
	"strings"
	"testing"
)

func TestGrokSessionDirFromPath(t *testing.T) {
	path := "/Users/x/.grok/sessions/%2Ftmp%2Fproj/019f283a-aaaa-7aaa-aaaa-aaaaaaaaaa01/events.jsonl"
	dir, sid, ok := GrokSessionDirFromPath(path)
	if !ok {
		t.Fatal("expected ok")
	}
	if sid != "019f283a-aaaa-7aaa-aaaa-aaaaaaaaaa01" {
		t.Fatalf("sid=%q", sid)
	}
	wantDir := "/Users/x/.grok/sessions/%2Ftmp%2Fproj/019f283a-aaaa-7aaa-aaaa-aaaaaaaaaa01"
	if dir != wantDir {
		t.Fatalf("dir=%q want %q", dir, wantDir)
	}
}

// TestParseSessionFromPathIn_SecondCodexHome pins the one thing the bare
// markers cannot do: name a Codex directory that is not ~/.codex.
//
// Before this, a runner row pointed at ~/codex-alt (or a fixture tree) read
// every session in it as "no live process" while codex was writing it, because
// the parser only knew the literal /.codex/ marker. That is a liveness answer
// wrong in the dangerous direction -- it says a running turn is dead.
func TestParseSessionFromPathIn_SecondCodexHome(t *testing.T) {
	const want = "01a23061-c7b9-7d82-b902-5aa346a9519b"
	rolloutRel := "/sessions/2026/12/01/rollout-2026-12-01T14-54-04-" + want + ".jsonl"
	lockRel := "/thread-writer-locks/" + want + ".lock"
	cases := []struct {
		name string
		home string
		path string
		ok   bool
	}{
		{"default home rollout", "/Users/x/.codex", "/Users/x/.codex" + rolloutRel, true},
		{"default home lock", "/Users/x/.codex", "/Users/x/.codex" + lockRel, true},
		{"second home rollout", "/Users/x/codex-alt", "/Users/x/codex-alt" + rolloutRel, true},
		{"second home lock", "/Users/x/codex-alt", "/Users/x/codex-alt" + lockRel, true},
		{"fixture home", "/private/tmp/fx", "/private/tmp/fx" + rolloutRel, true},
		{"trailing slash home", "/Users/x/codex-alt/", "/Users/x/codex-alt" + rolloutRel, true},
		// A marker match still answers when the home is not absolute: the caller
		// typed ~/codex-alt, and the standard marker is all this can resolve.
		{"unexpanded home falls back to marker", "~/.codex", "/Users/x/.codex" + rolloutRel, true},
		// A path outside the named home is not that home's session, even when its
		// basename carries a session uuid.
		{"other home's rollout", "/Users/x/codex-alt", "/Users/x/.codex" + rolloutRel, false},
		{"lock nested one level deeper", "/Users/x/codex-alt", "/Users/x/codex-alt/thread-writer-locks/sub/" + want + ".lock", false},
	}
	for _, tc := range cases {
		kind, id, ok := ParseSessionFromPathIn(tc.home, tc.path)
		if ok != tc.ok {
			t.Fatalf("%s: ok=%v want %v (kind=%q id=%q)", tc.name, ok, tc.ok, kind, id)
		}
		if !tc.ok {
			continue
		}
		if kind != "codex" || id != want {
			t.Fatalf("%s: kind=%q id=%q want codex/%s", tc.name, kind, id, want)
		}
	}
}

func TestParseSessionFromPath_CodexThreadWriterLock(t *testing.T) {
	const want = "01a064e5-b881-7bb0-b44b-ef6ddd27874d"
	cases := []struct {
		name string
		path string
		ok   bool
		id   string
	}{
		{
			name: "abs lock",
			path: "/Users/x/.codex/thread-writer-locks/" + want + ".lock",
			ok:   true,
			id:   want,
		},
		{
			name: "relative lock",
			path: ".codex/thread-writer-locks/" + want + ".lock",
			ok:   true,
			id:   want,
		},
		{
			name: "uppercase hex lowercased",
			path: "/Users/x/.codex/thread-writer-locks/" + strings.ToUpper(want) + ".lock",
			ok:   true,
			id:   want,
		},
		{
			name: "not a uuid",
			path: "/Users/x/.codex/thread-writer-locks/not-a-uuid.lock",
		},
		{
			name: "extra suffix",
			path: "/Users/x/.codex/thread-writer-locks/" + want + ".lock.bak",
		},
		{
			name: "prefixed basename",
			path: "/Users/x/.codex/thread-writer-locks/prefix-" + want + ".lock",
		},
		{
			name: "rollout still works",
			path: "/Users/x/.codex/sessions/2026/09/03/rollout-2026-09-03T09-32-51-" + want + ".jsonl",
			ok:   true,
			id:   want,
		},
		{
			name: "grok unchanged",
			path: "/Users/x/.grok/sessions/%2Ftmp/019f283a-aaaa-7aaa-aaaa-aaaaaaaaaa01/events.jsonl",
			ok:   true,
			id:   "019f283a-aaaa-7aaa-aaaa-aaaaaaaaaa01",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, sid, ok := ParseSessionFromPath(tc.path)
			if ok != tc.ok {
				t.Fatalf("ok=%v want %v kind=%q sid=%q", ok, tc.ok, kind, sid)
			}
			if !tc.ok {
				return
			}
			if strings.Contains(tc.path, ".grok/") {
				if kind != "grok" {
					t.Fatalf("kind=%q want grok", kind)
				}
			} else if kind != "codex" {
				t.Fatalf("kind=%q want codex", kind)
			}
			if sid != tc.id {
				t.Fatalf("sid=%q want %q", sid, tc.id)
			}
		})
	}
}

func TestParseSessionFromPath_DSHWriteLease(t *testing.T) {
	const id = "session-4a7802d3-18e0-4fd3-a7ef-a45447a78b81"
	kind, sid, ok := ParseSessionFromPath("/Users/x/.dsh/sessions/--proj--/" + id + "/session.lock")
	if !ok || kind != "dsh" || sid != id {
		t.Fatalf("got ok=%v kind=%q sid=%q", ok, kind, sid)
	}
	if _, _, ok := ParseSessionFromPath("/Users/x/.dsh/sessions/--proj--/" + id + "/session.v3.jsonl.zstd"); ok {
		t.Fatal("the log is not the write lease")
	}
	if _, _, ok := ParseSessionFromPath("/tmp/session.lock"); ok {
		t.Fatal("a lock outside the dsh sessions root is not a session")
	}
}

func TestResolveFromPID_GrokIgnoresDirectoryScanOpens(t *testing.T) {
	const want = "01a06639-3c96-7ff0-9256-fd0daa519985"
	const stale = "01a0464c-08e4-7061-a893-2773ce974845"
	staleDir := "/Users/x/.grok/sessions/%2Fold/" + stale
	staleSub := staleDir + "/subagents"
	primary := "/Users/x/.grok/sessions/%2Ftmp/" + want + "/events.jsonl"
	res, err := ResolveFromPID(200, Options{
		ListProcs: func() []Proc {
			return []Proc{
				{PID: 100, PPID: 1, Cmd: "agent-run"},
				{PID: 200, PPID: 100, Cmd: "/usr/local/bin/grok"},
			}
		},
		Lsof: func(pid int) []string {
			if pid == 200 {
				// Scan dirs first (old first-hit bug), then primary artifact.
				return []string{staleDir, staleSub, primary}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if res.Kind != "grok" || res.SessionID != want || res.Confidence != "hard" {
		t.Fatalf("res=%+v want session %s", res, want)
	}
}

func TestResolveFromPID_GrokDirectoryOnlyIsSoftMiss(t *testing.T) {
	const stale = "01a0464c-08e4-7061-a893-2773ce974845"
	staleDir := "/Users/x/.grok/sessions/%2Fold/" + stale
	res, err := ResolveFromPID(200, Options{
		ListProcs: func() []Proc {
			return []Proc{
				{PID: 200, PPID: 1, Cmd: "/usr/local/bin/grok"},
			}
		},
		Lsof: func(pid int) []string {
			if pid == 200 {
				return []string{staleDir, staleDir + "/subagents"}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if res.Kind != "none" || res.SessionID != "" || res.Confidence != "" {
		t.Fatalf("directory-only opens must soft-miss; got %+v", res)
	}
}

func TestIsGrokPrimarySessionOpenPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/x/.grok/sessions/%2Fa/01a06639-3c96-7ff0-9256-fd0daa519985/events.jsonl", true},
		{"/x/.grok/sessions/%2Fa/01a06639-3c96-7ff0-9256-fd0daa519985/updates.jsonl", true},
		{"/x/.grok/sessions/%2Fa/01a06639-3c96-7ff0-9256-fd0daa519985", false},
		{"/x/.grok/sessions/%2Fa/01a06639-3c96-7ff0-9256-fd0daa519985/summary.json", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isGrokPrimarySessionOpenPath(tc.path); got != tc.want {
			t.Fatalf("path %q: got %v want %v", tc.path, got, tc.want)
		}
	}
}

func TestResolveFromPID_CodexLockPath(t *testing.T) {
	const want = "01a064e5-b881-7bb0-b44b-ef6ddd27874d"
	lock := "/Users/x/.codex/thread-writer-locks/" + want + ".lock"
	res, err := ResolveFromPID(200, Options{
		ListProcs: func() []Proc {
			return []Proc{
				{PID: 100, PPID: 1, Cmd: "agent-run"},
				{PID: 200, PPID: 100, Cmd: "/usr/local/bin/codex"},
			}
		},
		Lsof: func(pid int) []string {
			if pid == 200 {
				return []string{lock}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if res.Kind != "codex" || res.SessionID != want || res.Confidence != "hard" {
		t.Fatalf("res=%+v", res)
	}
}

func TestParseLsofFnByPID(t *testing.T) {
	raw := []byte("p100\nf1\nn/tmp/a\np200\nn/tmp/b\nn/tmp/a\n")
	got := parseLsofFnByPID(raw)
	if len(got[100]) != 1 || got[100][0] != "/tmp/a" {
		t.Fatalf("pid 100: %#v", got[100])
	}
	if len(got[200]) != 2 {
		t.Fatalf("pid 200: %#v", got[200])
	}
}
