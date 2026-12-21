package sessionactivity

import (
	"os"
	"path/filepath"
	"testing"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// writeDSHSession lays one v4 session down in a DSH home.
func writeDSHSession(t *testing.T, home, sessionID string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "project", sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"session","version":4,"id":"` + sessionID + `","createdAt":10,"cwd":"/workspace","isSeeded":false,"delegationDepth":0,"agentPreset":"std-no-subagent"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A named directory is read from that directory. Without this a second DSH home
// -- a Session sources row that is not the process pin -- would answer about the
// pin's sessions instead of its own.
func TestReadSourceReadsADSHHomeThatIsNotThePin(t *testing.T) {
	Configure(Options{})
	t.Cleanup(func() { Configure(Options{}) })

	pin := t.TempDir()
	second := t.TempDir()
	Configure(Options{Home: pin})

	const pinnedID = "session-pinned"
	const secondID = "session-second"
	writeDSHSession(t, pin, pinnedID)
	writeDSHSession(t, second, secondID)

	// The pin cannot describe the other home's session. Without a hook that
	// answers liveness the reader abstains, which is the honest answer: an
	// Unanswered placeholder, never a phase borrowed from another directory.
	stray, err := ReadSource(Source{Runner: RunnerDSH, Home: pin}, secondID)
	if err != nil {
		t.Fatalf("read the pin: %v", err)
	}
	if !stray.Unanswered || stray.Kind == Idle {
		t.Fatalf("the pin described a session it does not hold: %+v", stray)
	}
	// The named directory answers for its own, through the same reader.
	snap, err := ReadSource(Source{ID: "dsh-second", Runner: RunnerDSH, Home: second}, secondID)
	if err != nil {
		t.Fatalf("read the second home: %v", err)
	}
	if snap.Home != second {
		t.Fatalf("snapshot home = %q, want %q", snap.Home, second)
	}
	if snap.SessionID != secondID {
		t.Fatalf("snapshot session = %q", snap.SessionID)
	}
}

// The reader seam sees the directory it was asked about, which is what proves
// the home was threaded rather than resolved again inside the reader.
func TestReadSourcePassesTheHomeToTheDSHReaders(t *testing.T) {
	seams := stubDSHSeams(t, &dshsessions.Tail{}, nil, dshHeaderInfo{}, nil)
	const home = "/tmp/somewhere-else"
	// A listed, running session takes the tail, which is the read that has to
	// name the directory.
	probe := Probe{RunStatus: func(string, string) Lookup {
		return Lookup{Answered: true, Present: true, Running: true}
	}}

	if _, err := probe.ReadSource(Source{Runner: RunnerDSH, Home: home}, "session-x"); err != nil {
		t.Fatalf("read: %v", err)
	}
	if seams.lastHome != home {
		t.Fatalf("reader was given home %q, want %q", seams.lastHome, home)
	}
}

// All three observations belong to the directory, not to the process: the
// verdict for a session in one home must never be composed from another home's
// daemon or another home's lease scan.
//
// This is the regression behind "the new-session row moved and the other home's
// sessions went disconnected": both hooks used to be asked without a home, so
// the only directory they could answer about was the one the process wrote to.
func TestReadSourceAsksEveryHookAboutItsOwnHome(t *testing.T) {
	stubDSHSeams(t, &dshsessions.Tail{}, nil, dshHeaderInfo{}, nil)
	const home = "/tmp/second-home"
	var asked []string
	probe := Probe{
		RunStatus: func(gotHome, id string) Lookup {
			asked = append(asked, "run:"+gotHome)
			return Lookup{Answered: true, Present: true, Running: true}
		},
		Outcome: func(gotHome, id string) DurableOutcome {
			asked = append(asked, "outcome:"+gotHome)
			return DurableOutcome{}
		},
		Writers: func(gotHome, id string) (bool, bool) {
			asked = append(asked, "writer:"+gotHome)
			return false, false
		},
	}
	if _, err := probe.ReadSource(Source{Runner: RunnerDSH, Home: home}, "session-x"); err != nil {
		t.Fatalf("read: %v", err)
	}
	// A running answer still consults the fold to see whether the log recorded a
	// newer ending; both hooks must get this home. The lease hook is exercised
	// below with an absent answer.
	if len(asked) != 2 || asked[0] != "run:"+home || asked[1] != "outcome:"+home {
		t.Fatalf("hooks were asked %v, want [run:%s outcome:%s]", asked, home, home)
	}

	asked = nil
	probe.RunStatus = func(gotHome, id string) Lookup {
		asked = append(asked, "run:"+gotHome)
		return Lookup{Answered: true}
	}
	probe.Outcome = func(gotHome, id string) DurableOutcome {
		asked = append(asked, "outcome:"+gotHome)
		return DurableOutcome{Known: true, Current: true, Running: true}
	}
	probe.Writers = func(gotHome, id string) (bool, bool) {
		asked = append(asked, "writer:"+gotHome)
		return true, true
	}
	if _, err := probe.ReadSource(Source{Runner: RunnerDSH, Home: home}, "session-x"); err != nil {
		t.Fatalf("read with an open turn: %v", err)
	}
	for _, got := range asked {
		if got != "run:"+home && got != "outcome:"+home && got != "writer:"+home {
			t.Fatalf("a hook was asked about another directory: %v", asked)
		}
	}
	if len(asked) != 3 {
		t.Fatalf("hooks were asked %v, want one question each", asked)
	}
}

// An empty home is the process pin, which is what every caller with one
// directory means.
func TestReadSourceWithNoHomeUsesThePin(t *testing.T) {
	Configure(Options{})
	t.Cleanup(func() { Configure(Options{}) })

	pin := t.TempDir()
	Configure(Options{Home: pin})
	const sessionID = "session-pinned"
	writeDSHSession(t, pin, sessionID)

	if _, err := ReadSource(Source{Runner: RunnerDSH}, sessionID); err != nil {
		t.Fatalf("read the pin: %v", err)
	}
}
