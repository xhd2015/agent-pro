package models

import (
	"context"
	"strings"

	"github.com/xhd2015/agent-pro/agent/exec/tool_exec"
)

// List runs `opencode models` and returns every model id it prints, in the
// order the CLI prints them.
//
// dir is where the command runs. Without it the probe inherits the caller's
// working directory, which for a server is not the repository being worked on:
// the project resolved, the config loaded and the failure reported all belong
// to the wrong tree. bin pins the executable so the probe and the run it feeds
// can never be two different installs.
func List(dir, bin string) ([]string, error) {
	return ListContext(context.Background(), dir, bin)
}

// ListContext is List with a deadline. A CLI that hangs while booting must not
// hold the caller forever: the catalogue is advisory, and the caller can fall
// back to what it already knows.
func ListContext(ctx context.Context, dir, bin string) ([]string, error) {
	cmd, err := tool_exec.NewContext(ctx, "opencode", []string{"models"}, &tool_exec.Options{Dir: dir, CustomPath: bin})
	if err != nil {
		return nil, err
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, err
	}
	models := make([]string, 0, 64)
	for _, model := range strings.Split(string(output), "\n") {
		if model = strings.TrimSpace(model); model != "" {
			models = append(models, model)
		}
	}
	return models, nil
}

// IsFree reports whether a model id belongs to a free tier. It is the broad
// answer: several providers publish `:free` models.
func IsFree(model string) bool {
	return strings.Contains(model, "free") || strings.HasPrefix(model, "opencode/") && strings.Contains(model, "-free")
}

// IsAnonymousFree reports whether a model runs with no account at all.
//
// Only OpenCode's own `opencode/*-free` models do. `kilo/…:free` and
// `openrouter/…:free` need their provider's key, so a caller that runs the CLI
// with an empty credential directory must not pick them: it would trade a
// working install for a 401.
func IsAnonymousFree(model string) bool {
	return strings.HasPrefix(model, "opencode/") && strings.Contains(model, "-free")
}

// ListFree returns the free models and the one to use when the caller has no
// model of its own.
//
// The selection prefers an anonymous OpenCode free model over the first free
// model in the list. The CLI orders its catalogue, not our needs: the first
// free id may be a `kilo/…:free` that only works with that provider's key.
func ListFree(dir, bin string) (models []string, selected string, err error) {
	all, err := List(dir, bin)
	if err != nil {
		return nil, "", err
	}
	models, selected = FreeAndPreferred(all)
	return models, selected, nil
}

// FreeAndPreferred is ListFree without the CLI: it keeps the free ids and
// picks the one to use. It is exported so the selection rule is testable
// against a catalogue instead of whatever the machine has installed.
func FreeAndPreferred(all []string) (models []string, selected string) {
	for _, model := range all {
		if IsFree(model) {
			models = append(models, model)
		}
	}
	for _, model := range models {
		if IsAnonymousFree(model) {
			return models, model
		}
	}
	if len(models) > 0 {
		selected = models[0]
	}
	return models, selected
}
