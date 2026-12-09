// Package sessionscli is `agent-pro sessions`: the CLI face of the session
// registry.
//
// It lives here rather than in cmd/agent-pro so it can be tested without a
// process, and so the cmd module stays a thin wiring layer.
package sessionscli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionregistry"
	"github.com/xhd2015/less-gen/flags"
)

// Help is the command help.
const Help = `
Usage: agent-pro sessions [OPTIONS]

List sessions from every configured directory, across runners.

A directory is not a runner: one machine can hold two Codex homes, or a second
DSH home beside the one this process writes to. --source names one, as
RUNNER=DIR, and may be repeated.

Options:
  --source RUNNER=DIR   read DIR as RUNNER's sessions (repeatable; default: the
                        runner's own home, plus $DSH_HOME/~/.dsh)
  --limit N             show at most N sessions per source (default: 20)
  --json                machine-readable document, no ANSI
  -h,--help             show this help

Examples:
  agent-pro sessions
  agent-pro sessions --source codex=~/.codex --limit 5
  agent-pro sessions --source dsh=~/.dsh-go --source codex=~/.codex --json
`

// CommandHelpLine is the root help row.
const CommandHelpLine = `  sessions          list sessions from every configured directory (multi-runner)`

// Run lists sessions across sources.
//
// It is the CLI face of the session registry: the same sources the board reads,
// the same folds, the same phase words. A row it cannot read is a warning on
// stderr with a zero exit -- one broken directory must not hide the sessions the
// others answered.
func Run(args []string, stdout, stderr io.Writer, homeDir func() (string, error)) error {
	return runSessions(args, stdout, stderr, homeDir)
}

func runSessions(args []string, stdout, stderr io.Writer, homeDir func() (string, error)) error {
	// Help is answered here rather than by the flag builder: the builder prints to
	// the process's own stdout and exits, which no test can observe and no caller
	// can redirect.
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			fmt.Fprint(stdout, strings.TrimPrefix(Help, "\n"))
			return nil
		}
	}

	var sourceFlags []string
	var limit int
	var jsonMode bool
	remaining, err := flags.New().
		StringSlice("--source", &sourceFlags).
		Int("--limit", &limit).
		Bool("--json", &jsonMode).
		Parse(args)
	if err != nil {
		return err
	}
	if len(remaining) > 0 {
		return fmt.Errorf("unexpected argument: %s", remaining[0])
	}
	if limit == 0 {
		limit = 20
	}
	if limit < 0 {
		return fmt.Errorf("--limit must be >= 0, got %d", limit)
	}

	home, err := homeDir()
	if err != nil {
		return fmt.Errorf("find home dir: %w", err)
	}
	sources, err := parseSessionSources(sourceFlags, home)
	if err != nil {
		return err
	}

	// The registry is built over the requested directories only. Nothing else is
	// read, so a CLI run never folds a home the caller did not name.
	registry := sessionregistry.New(sessionregistry.Options{Sources: sources})
	type sourceResult struct {
		Source string                    `json:"source"`
		Runner string                    `json:"runner"`
		Home   string                    `json:"home"`
		Cache  string                    `json:"cache,omitempty"`
		Error  string                    `json:"error,omitempty"`
		Rows   []sessionregistry.Session `json:"sessions"`
	}
	results := make([]sourceResult, 0, len(sources))
	for _, src := range sources {
		result := sourceResult{Source: src.ID, Runner: src.Runner, Home: src.Home}
		rows, listErr := registry.List(src.ID, limit)
		if listErr != nil {
			result.Error = listErr.Error()
			fmt.Fprintf(stderr, "warning: %s: %v\n", src.Home, listErr)
		} else {
			result.Rows = rows
			result.Cache = registry.CacheDir(src.ID)
		}
		results = append(results, result)
	}

	if jsonMode {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Sources []sourceResult `json:"sources"`
		}{Sources: results})
	}

	if len(results) == 0 {
		fmt.Fprintln(stdout, "no session sources")
		return nil
	}
	for i, result := range results {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		fmt.Fprintf(stdout, "%s (%s, %s)\n", result.Source, result.Runner, shortenHomePath(result.Home, home))
		if result.Error != "" {
			fmt.Fprintf(stdout, "  (error: %s)\n", result.Error)
			continue
		}
		if len(result.Rows) == 0 {
			fmt.Fprintln(stdout, "  No sessions found")
			continue
		}
		writeSessionTable(stdout, result.Rows)
	}
	return nil
}

// writeSessionTable prints one source's rows, newest first.
func writeSessionTable(w io.Writer, rows []sessionregistry.Session) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tLIVE\tPHASE\tUPDATED\tTITLE")
	for _, row := range rows {
		live := "no"
		if row.Live {
			live = "yes"
		}
		phase := row.Phase
		if phase == "" {
			phase = row.Outcome
		}
		if phase == "" {
			phase = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			row.ID, live, phase, sessionAge(row.UpdatedAt), truncateSessionTitle(row.Title))
	}
	_ = tw.Flush()
}

// sessionAge renders a millisecond timestamp as an age, because a table of
// absolute times makes the reader compute the order they already have.
func sessionAge(atMillis int64) string {
	if atMillis <= 0 {
		return "-"
	}
	idle := time.Since(time.UnixMilli(atMillis))
	switch {
	case idle < time.Minute:
		return fmt.Sprintf("%ds ago", int(idle.Seconds()))
	case idle < time.Hour:
		return fmt.Sprintf("%dm ago", int(idle.Minutes()))
	case idle < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(idle.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(idle.Hours()/24))
	}
}

// truncateSessionTitle keeps a row one line wide. The cap is the table's, not
// the session's: --json carries the whole string.
func truncateSessionTitle(title string) string {
	title = strings.Join(strings.Fields(title), " ")
	runes := []rune(title)
	if len(runes) <= 48 {
		return title
	}
	return string(runes[:48]) + "…"
}

// shortenHomePath renders a directory the way the rest of the CLI does.
func shortenHomePath(path, home string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return "-"
	}
	if home != "" && strings.HasPrefix(path, home+string(os.PathSeparator)) {
		return "~" + strings.TrimPrefix(path, home)
	}
	if path == home {
		return "~"
	}
	return path
}

// parseSessionSources reads the --source flags, or falls back to each runner's
// own home when none was given.
//
// A flag value is RUNNER=DIR. DIR keeps a leading ~ so the flag reads the way a
// reader would type it; it is expanded here, once.
func parseSessionSources(values []string, home string) ([]sessionregistry.Source, error) {
	if len(values) == 0 {
		return []sessionregistry.Source{{
			ID:     "dsh",
			Runner: sessionactivity.RunnerDSH,
			Home:   defaultDSHHome(home),
		}}, nil
	}
	seen := map[string]bool{}
	out := make([]sessionregistry.Source, 0, len(values))
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		runner, dir, ok := strings.Cut(value, "=")
		if !ok {
			return nil, fmt.Errorf("--source expects RUNNER=DIR, got %q", raw)
		}
		runner = strings.ToLower(strings.TrimSpace(runner))
		if runner == "" {
			return nil, fmt.Errorf("--source %q names no runner", raw)
		}
		expanded, err := sessionactivity.ExpandHome(strings.TrimSpace(dir), home)
		if err != nil {
			return nil, err
		}
		if expanded == "" {
			return nil, fmt.Errorf("--source %q names no directory", raw)
		}
		key := runner + "@" + expanded
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, sessionregistry.Source{
			ID:     sessionactivity.SourceID(runner, expanded),
			Runner: runner,
			Home:   expanded,
		})
	}
	return out, nil
}

// defaultDSHHome is the DSH home this process would read: $DSH_HOME, else ~/.dsh.
func defaultDSHHome(home string) string {
	if dir := strings.TrimSpace(os.Getenv("DSH_HOME")); dir != "" {
		if expanded, err := sessionactivity.ExpandHome(dir, home); err == nil {
			return expanded
		}
		return dir
	}
	return joinHome(home, ".dsh")
}

func joinHome(home, name string) string {
	if home == "" {
		return name
	}
	return strings.TrimRight(home, string(os.PathSeparator)) + string(os.PathSeparator) + name
}
