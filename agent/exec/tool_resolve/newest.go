package tool_resolve

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NewestTool is the highest version of a tool found on the search path.
type NewestTool struct {
	// Path is the executable that won. It is absolute when it came from a
	// search directory.
	Path string
	// Version is the version the executable reported. Empty when no candidate
	// answered: the winner is then the first executable, exactly LookPath.
	Version string
}

// versionProbeTimeout bounds one `--version` call. A tool that hangs must not
// hold a commit-message generation for longer than this.
const versionProbeTimeout = 5 * time.Second

var (
	newestMu    sync.Mutex
	newestCache = map[string]NewestTool{}
)

// LookPathNewest resolves a tool the way LookPath does, then keeps the newest
// installed version instead of the first one on PATH.
//
// Two OpenCode versions coexist on a machine: the npm one earlier on PATH and
// a newer one in ~/.opencode/bin. They share a data directory but not a
// session schema, so "the first opencode" is how a working install silently
// became a broken one. Callers that only need *a* binary keep LookPath;
// callers that must pick one consistently use this and pass the result to
// every command of the same operation.
//
// Versions are compared numerically (1.9.0 < 1.18.18), a release sorts above
// its own prerelease, and a candidate that prints nothing parsable is skipped.
// When no candidate reports a version the first executable wins and Version is
// empty: the fallback is LookPath, never "no tool".
//
// Successful resolutions are cached per process: PATH and installed versions
// do not change under a running server, and a commit-message generation probes
// the same tool more than once.
func LookPathNewest(name string) (NewestTool, error) {
	newestMu.Lock()
	if tool, ok := newestCache[name]; ok {
		newestMu.Unlock()
		return tool, nil
	}
	newestMu.Unlock()

	tool, err := lookPathNewestIn(name, searchDirs())
	if err != nil {
		return NewestTool{}, err
	}

	newestMu.Lock()
	newestCache[name] = tool
	newestMu.Unlock()
	return tool, nil
}

// searchDirs is the ordered directory list both LookPath and LookPathNewest
// search. It is a function so tests can replace the list without touching PATH.
func searchDirs() []string {
	dirs := strings.Split(GetFullSearchPATH(), ":")
	out := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if dir = strings.TrimSpace(dir); dir != "" {
			out = append(out, dir)
		}
	}
	return out
}

// lookPathNewestIn is the search itself. It is separate from LookPathNewest so
// a test can hand it two directories with fake executables and assert the
// choice without depending on what the machine has installed.
func lookPathNewestIn(name string, dirs []string) (NewestTool, error) {
	if strings.Contains(name, "/") {
		if !isExecutable(name) {
			return NewestTool{}, &lookPathError{name: name}
		}
		version, _ := probeVersion(name)
		return NewestTool{Path: name, Version: version}, nil
	}

	candidates := executableCandidates(name, dirs)
	if len(candidates) == 0 {
		return NewestTool{}, &lookPathError{name: name}
	}

	type scored struct {
		path       string
		version    string
		line       semver
		hasVersion bool
	}
	best := scored{path: candidates[0]}
	for _, candidate := range candidates {
		raw, ok := probeVersion(candidate)
		if !ok {
			continue
		}
		parsed, valid := parseSemver(raw)
		if !valid {
			continue
		}
		if best.hasVersion && !parsed.after(best.line) {
			continue
		}
		best = scored{path: candidate, version: raw, line: parsed, hasVersion: true}
	}

	if !best.hasVersion {
		// No candidate answered: keep the first executable, which is what
		// LookPath returns. Version stays empty so callers can say so.
		return NewestTool{Path: candidates[0]}, nil
	}
	return NewestTool{Path: best.path, Version: best.version}, nil
}

// executableCandidates lists every executable `name` on the search path, in
// order, with symlink aliases collapsed: a node install may link its binary
// and adding the same file twice would only cost another probe.
func executableCandidates(name string, dirs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, dir := range dirs {
		candidate := filepath.Join(dir, name)
		if !isExecutable(candidate) {
			continue
		}
		key := candidate
		if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
			key = resolved
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, candidate)
	}
	return out
}

// probeVersion reads the first line a tool prints for --version. Both stdout
// and stderr are accepted: tools disagree about which one carries it.
func probeVersion(path string) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), versionProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, "--version")
	output, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(output))
	if text == "" {
		return "", false
	}
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = strings.TrimSpace(text[:i])
	}
	if err != nil && !looksLikeVersion(text) {
		return "", false
	}
	return text, true
}

func looksLikeVersion(text string) bool {
	_, ok := parseSemver(text)
	return ok
}

var semverPattern = regexp.MustCompile(`(?i)(?:^|[^0-9a-z])v?(\d+)\.(\d+)(?:\.(\d+))?(-[0-9a-z][0-9a-z.-]*)?`)

// semver is the numeric part of a version plus whether it is a prerelease.
type semver struct {
	major, minor, patch int
	prerelease          bool
}

func parseSemver(text string) (semver, bool) {
	match := semverPattern.FindStringSubmatch(text)
	if match == nil {
		return semver{}, false
	}
	var out semver
	out.major, _ = strconv.Atoi(match[1])
	out.minor, _ = strconv.Atoi(match[2])
	if match[3] != "" {
		out.patch, _ = strconv.Atoi(match[3])
	}
	out.prerelease = match[4] != ""
	return out, true
}

// after reports whether s is strictly newer than other.
func (s semver) after(other semver) bool {
	if s.major != other.major {
		return s.major > other.major
	}
	if s.minor != other.minor {
		return s.minor > other.minor
	}
	if s.patch != other.patch {
		return s.patch > other.patch
	}
	// Same numbers: a release outranks a prerelease of itself.
	return !s.prerelease && other.prerelease
}

// NewestCall is one candidate a resolution considered. It exists so a caller
// can say which install lost and why, instead of naming only the winner.
type NewestCall struct {
	Path    string
	Version string
	Skipped bool
}

// Describe lists every executable the search path offers for name, in search
// order, with the version each reports. LookPathNewest's winner is the first
// entry whose Version is the newest; callers log this once per operation so a
// later "it broke" report can name the binary that ran.
func Describe(name string) []NewestCall {
	dirs := searchDirs()
	if strings.Contains(name, "/") {
		if !isExecutable(name) {
			return nil
		}
		version, _ := probeVersion(name)
		return []NewestCall{{Path: name, Version: version}}
	}
	candidates := executableCandidates(name, dirs)
	calls := make([]NewestCall, 0, len(candidates))
	for _, candidate := range candidates {
		version, ok := probeVersion(candidate)
		calls = append(calls, NewestCall{Path: candidate, Version: version, Skipped: !ok})
	}
	return calls
}

// FormatNewest renders one resolution for a log line. It is the sentence the
// Code tab shows, so it names the winner with its version and the paths that
// lost.
func FormatNewest(name string, tool NewestTool) string {
	if tool.Path == "" {
		return fmt.Sprintf("%s: not found", name)
	}
	label := tool.Path
	if tool.Version != "" {
		// Tools disagree about the banner: `1.18.18`, `opencode v2.2.7`.
		// Report the version part only, so the log never reads `vopencode`.
		if match := semverPattern.FindStringSubmatch(tool.Version); match != nil {
			version := match[1] + "." + match[2]
			if match[3] != "" {
				version += "." + match[3]
			}
			version += match[4]
			label += " (v" + version + ")"
		} else {
			label += " (" + tool.Version + ")"
		}
	}
	var others []string
	for _, call := range Describe(name) {
		if samePath(call.Path, tool.Path) {
			continue
		}
		version := call.Version
		if version == "" {
			version = "no version"
		}
		others = append(others, call.Path+" ("+version+")")
	}
	if len(others) == 0 {
		return name + ": " + label
	}
	return name + ": " + label + "; skipped " + strings.Join(others, ", ")
}

func samePath(a, b string) bool {
	if a == b {
		return true
	}
	resolvedA, errA := filepath.EvalSymlinks(a)
	resolvedB, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && resolvedA == resolvedB
}

// isWindows reports whether this build runs on Windows. Executable fixtures in
// tests are shell scripts, so those tests skip there.
func isWindows() bool { return runtime.GOOS == "windows" }
