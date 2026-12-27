package sessionactivity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/xhd2015/agent-pro/pkgs/agenttty"
)

// ReadSource reports one session's activity in the directory it was found in.
//
// It is the reader a caller with more than one directory per runner uses. Read
// stays the answer for "the runner's own home", so an existing caller keeps its
// meaning; this one names the directory, which is the only way two Codex trees
// (or two DSH homes) can be told apart.
//
// Activity only: a transcript is a runner capability (TranscriptReader), never a
// second return value here. One call answering both was what made a neutral
// reader own a runner's row format.
func ReadSource(src Source, sessionID string) (Snapshot, error) {
	return ProbeForSource(src).ReadSource(src, sessionID)
}

// SettleSource answers one session's activity and, when the evidence behind the
// answer is behind the log or was sampled before the newest write, advances it
// once before answering: the fold is caught up to the log, the liveness batch
// is sampled again instead of served from its cache, and an open turn's write
// lease is scanned again.
//
// It never waits: one advance, one verdict. A source whose runner has nothing
// to advance answers its ordinary read here. Callers about to act on the
// answer use this instead of ReadSource so an abstention is not simply handed
// back a second time.
func SettleSource(ctx context.Context, src Source, sessionID string) (Snapshot, error) {
	return ProbeForSource(src).SettleSource(ctx, src, sessionID)
}

// SettleSource answers one session's activity through this probe, advancing
// its evidence once when the probe offers a Settle hook.
func (p Probe) SettleSource(ctx context.Context, src Source, sessionID string) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if p.Settle != nil {
		return p.Settle(ctx, src, sessionID)
	}
	return p.ReadSource(src, sessionID)
}

// ReadSource reports one session's activity in the source's directory.
func (p Probe) ReadSource(src Source, sessionID string) (Snapshot, error) {
	src = src.Normalize()
	if src.Runner == "" {
		return Snapshot{}, fmt.Errorf("runner is required")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return Snapshot{}, fmt.Errorf("session id is required")
	}
	switch src.Runner {
	case RunnerDSH:
		if p.DSH != nil {
			return p.DSH(sessionID)
		}
		// A named directory wins over the process pin: that is what makes a
		// second DSH home readable at all.
		snap, err := readDSHStatus(sessionID, dshSourcesOfHome(p, src.Home))
		return stampHome(snap, src.Home), err
	case RunnerGrok:
		if p.Grok != nil {
			snap, err := p.Grok(sessionID)
			return withChatOutcome(snap, err, p, src, sessionID)
		}
		snap, err := readGrok(homeOr(src, DefaultHome(RunnerGrok)), sessionID)
		return withChatOutcome(snap, err, p, src, sessionID)
	case RunnerCodex:
		if p.Codex != nil {
			snap, err := p.Codex(sessionID)
			return withChatOutcome(snap, err, p, src, sessionID)
		}
		snap, err := readCodex(homeOr(src, DefaultHome(RunnerCodex)), sessionID)
		return withChatOutcome(snap, err, p, src, sessionID)
	default:
		return Snapshot{}, fmt.Errorf("unknown runner: %s", src.Runner)
	}
}

// SourceFor resolves a source by id, then by (runner, home). It reports false
// when the configured list does not hold it, so a caller can refuse to answer
// rather than guess a directory.
func SourceFor(id, runner, home string) (Source, bool) {
	id = strings.TrimSpace(id)
	runner = strings.ToLower(strings.TrimSpace(runner))
	home = strings.TrimSpace(home)
	for _, src := range sourcesOption() {
		if id != "" && src.ID == id {
			return src, true
		}
		if id == "" && src.Runner == runner && src.Home == home {
			return src, true
		}
	}
	if id == "" && runner != "" {
		// The runner's own home is always addressable, configured or not: it is
		// what Read(runner, id) means.
		return Source{Runner: runner, Home: home}, true
	}
	return Source{}, false
}

// withChatOutcome attaches the turn ending a chat runner's fold recorded, when
// that fold is current.
//
// The ending is a durable fact of the log and it is the one thing the chat
// classifier cannot say: liveness plus the newest message tells a session's
// phase, not which of its turns is over -- which is what a caller awaiting a
// round reads. Only a current fold testifies: a record behind the newest rows
// cannot say how the turn those rows opened ended, and answering from it is how an
// open turn gets called closed. LastEventAt is deliberately not taken here: the
// contract keeps a verdict and its event clock in one read, and a chat verdict's
// clock comes from the reader that produced the phase.
func withChatOutcome(snap Snapshot, err error, p Probe, src Source, sessionID string) (Snapshot, error) {
	if err != nil {
		return snap, err
	}
	if snap.Outcome != "" {
		return snap, nil
	}
	out := pickOutcome(homeOr(src, DefaultHome(src.Runner)), sessionID, p.outcomeSource())
	if !out.Known || !out.Current || out.Last == "" {
		snap.OutcomeMissing = true
		return snap, nil
	}
	snap.Outcome = out.Last
	return snap, nil
}

// stampHome records the directory an answer came from, so a caller can tell two
// directories of one runner apart. An empty home stays empty: it means the
// process pin, which is not a directory this layer was given.
func stampHome(snap Snapshot, home string) Snapshot {
	if snap.Home == "" && strings.TrimSpace(home) != "" {
		snap.Home = strings.TrimSpace(home)
	}
	return snap
}

func homeOr(src Source, fallback string) string {
	if strings.TrimSpace(src.Home) != "" {
		return src.Home
	}
	return fallback
}

// Source is one directory a reader may be asked about.
//
// It is the one source type in agent-pro: the registry, the activity reader and
// the CLI all take this struct, so a directory that arrives at the registry is
// the same value a caller can hand to ReadSource. Enabled is deliberately absent
// -- whether a directory is switched on is a product setting, and a reader that
// is asked about a directory must read it.
type Source struct {
	// ID names the entry. It is what callers pass back in, so a board row can
	// carry "where this came from" without re-deriving a path. Empty means the
	// entry is addressed by (Runner, Home).
	ID string
	// Runner is the agent the directory belongs to: dsh, grok, codex.
	Runner string
	// Home is the data directory. Empty means the runner's own default, which is
	// the process-pinned DSH home for dsh and the dotdir for the others.
	Home string
}

// Normalize cleans a source without changing its meaning.
func (s Source) Normalize() Source {
	return Source{
		ID:     strings.TrimSpace(s.ID),
		Runner: strings.ToLower(strings.TrimSpace(s.Runner)),
		Home:   strings.TrimSpace(s.Home),
	}
}

// Key is the source's identity in a fold cache, so two directories of one
// runner never share a record.
func (s Source) Key() string {
	n := s.Normalize()
	return n.Runner + "@" + n.Home
}

// SourceID is the one id rule for a directory.
//
// Settings, the registry and the CLI all name a directory this way, because a
// source id that three layers compute three ways is a source id that does not
// match: a row the operator added would arrive at the registry under a different
// name than the one that was stored, and every lookup by id would miss.
//
// A directory-less source is its runner (there is only one such directory per
// runner); anything else carries a digest of the resolved path, so a reinstall
// keeps the id and a moved directory does not inherit it.
func SourceID(runner, home string) string {
	runner = strings.ToLower(strings.TrimSpace(runner))
	home = strings.TrimSpace(home)
	if home == "" {
		return runner
	}
	sum := sha256.Sum256([]byte(filepath.Clean(home)))
	return runner + "-" + hex.EncodeToString(sum[:6])
}

// SameDir reports whether two paths name the same directory. Either being empty
// is not a match: "no directory" is not a directory.
func SameDir(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// ExpandHome resolves a leading ~ against homeDir and makes the path absolute.
//
// homeDir is a parameter rather than a call to os.UserHomeDir so a test -- and
// the CLI, which resolves the home once for every flag -- can name the directory
// a path is relative to.
func ExpandHome(value, homeDir string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	homeDir = strings.TrimSpace(homeDir)
	if value == "~" {
		if homeDir == "" {
			return "", fmt.Errorf("expand %q: no home directory", value)
		}
		value = homeDir
	} else if strings.HasPrefix(value, "~/") || strings.HasPrefix(value, `~\`) {
		if homeDir == "" {
			return "", fmt.Errorf("expand %q: no home directory", value)
		}
		value = filepath.Join(homeDir, value[2:])
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", value, err)
	}
	return absolute, nil
}

// DefaultHome is the directory a runner reads when a caller names none.
//
// It is env-aware ($CODEX_HOME, $GROK_HOME) for the same reason the readers are:
// settings and the readers must not disagree about where a runner lives. DSH has
// no entry -- its one default is the process pin, which only the process that
// owns the backend can name.
func DefaultHome(runner string) string {
	switch strings.ToLower(strings.TrimSpace(runner)) {
	case RunnerCodex:
		return agenttty.CodexHome()
	case RunnerGrok:
		return agenttty.GrokHome()
	default:
		return ""
	}
}
