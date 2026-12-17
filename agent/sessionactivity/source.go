package sessionactivity

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
)

// ReadSource reports one session's activity in the directory it was found in.
//
// It is the reader a caller with more than one directory per runner uses. Read
// and Follow stay the answer for "the runner's own home", so an existing caller
// keeps its meaning; this one names the directory, which is the only way two
// Codex trees (or two DSH homes) can be told apart.
func ReadSource(src Source, sessionID string) (Snapshot, error) {
	return ProbeForSource(src).ReadSource(src, sessionID)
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
			return p.Grok(sessionID)
		}
		return readGrok(homeOr(src, DefaultHome(RunnerGrok)), sessionID)
	case RunnerCodex:
		if p.Codex != nil {
			return p.Codex(sessionID)
		}
		return readCodex(homeOr(src, DefaultHome(RunnerCodex)), sessionID)
	default:
		return Snapshot{}, fmt.Errorf("unknown runner: %s", src.Runner)
	}
}

// FollowSource returns activity plus a transcript tail for one source.
func FollowSource(src Source, sessionID string, afterSeq int64, tail int) (Snapshot, []dshsessions.TranscriptRow, error) {
	return ProbeForSource(src).FollowSource(src, sessionID, afterSeq, tail)
}

// FollowSource returns activity plus a transcript tail for one source.
func (p Probe) FollowSource(src Source, sessionID string, afterSeq int64, tail int) (Snapshot, []dshsessions.TranscriptRow, error) {
	src = src.Normalize()
	if src.Runner == "" {
		return Snapshot{}, nil, fmt.Errorf("runner is required")
	}
	if tail < 0 {
		return Snapshot{}, nil, fmt.Errorf("tail must be non-negative")
	}
	switch src.Runner {
	case RunnerDSH:
		snap, rows, err := followDSHStatus(sessionID, afterSeq, tail, dshSourcesOfHome(p, src.Home))
		return stampHome(snap, src.Home), rows, err
	case RunnerGrok:
		return followGrok(homeOr(src, DefaultHome(RunnerGrok)), sessionID, afterSeq, tail)
	case RunnerCodex:
		return followCodex(homeOr(src, DefaultHome(RunnerCodex)), sessionID, afterSeq, tail)
	default:
		return Snapshot{}, nil, fmt.Errorf("unknown runner: %s", src.Runner)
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
