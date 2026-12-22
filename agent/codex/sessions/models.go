package sessions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/codex/appserver"
)

// ErrModelNoService reports a model change this home has no service to carry:
// the managed app-server is not running and the caller did not allow starting
// it.
var ErrModelNoService = errors.New("no codex app server is serving this home")

// ErrModelBusy reports a thread another writer owns. Loading it to change its
// settings would be a second writer on one rollout, which is the guard the
// delivery path refuses for the same reason.
var ErrModelBusy = errors.New("another writer owns this codex session")

// SetModel writes a model route onto one thread's own settings, so the next
// turn runs on it whoever starts it.
//
// Codex records the route in the thread, not in a per-client pending slot: the
// thread has to be loaded first (thread/resume), which is why this is a call of
// its own rather than a field on a prompt.
func SetModel(ctx context.Context, codexHome, sessionID, model, effort string, allowStart bool) error {
	return SetModelWithConfig(ctx, codexHome, sessionID, model, effort, allowStart, nil)
}

// SetModelWithConfig is SetModel with the per-thread config (compaction
// overrides) every resume must carry so loading the thread does not clear them.
func SetModelWithConfig(ctx context.Context, codexHome, sessionID, model, effort string, allowStart bool, threadConfig *adhoc.CodexThreadConfig) error {
	sessionID = strings.TrimSpace(sessionID)
	model = strings.TrimSpace(model)
	if sessionID == "" {
		return fmt.Errorf("codex session is required")
	}
	if model == "" {
		return fmt.Errorf("codex model is required")
	}
	if !AppServerReady(ctx, codexHome, allowStart) {
		return ErrModelNoService
	}
	callCtx, cancel := context.WithTimeout(ctx, appServerCallTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, codexHome)
	if err != nil {
		return ErrModelNoService
	}
	defer client.Close()
	// A thread the service is already holding is loaded: resuming it would read
	// its rollout, and a thread that was just started has none written yet.
	loaded, loadErr := client.LoadedThreadIDs(callCtx)
	alreadyLoaded := loadErr == nil && containsString(loaded, sessionID)
	if !alreadyLoaded {
		if threadConfig != nil && !threadConfig.Empty() {
			if _, err := client.ResumeThreadWith(callCtx, appserver.ResumeParams{ThreadID: sessionID, Config: threadConfig, ExcludeTurns: true}); err != nil {
				if codexWriterConflict(err) {
					return ErrModelBusy
				}
				return fmt.Errorf("load codex thread: %w", err)
			}
		} else if _, err := client.ResumeThread(callCtx, sessionID); err != nil {
			if codexWriterConflict(err) {
				return ErrModelBusy
			}
			return fmt.Errorf("load codex thread: %w", err)
		}
	}
	if err := client.ThreadSettingsUpdate(callCtx, sessionID, model, strings.TrimSpace(effort)); err != nil {
		return fmt.Errorf("set codex thread model: %w", err)
	}
	return nil
}

// ThreadModels answers the models the managed app-server offers, when one is
// serving this home.
//
// It is a read of the service's own registry: it neither starts the service nor
// resumes a thread. ok=false means no service answered, which leaves the caller
// to its file-backed list.
func ThreadModels(ctx context.Context, codexHome string) ([]appserver.ModelEntry, bool) {
	callCtx, cancel := context.WithTimeout(ctx, appServerCallTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, codexHome)
	if err != nil {
		return nil, false
	}
	defer client.Close()
	entries, err := client.ModelList(callCtx)
	if err != nil || len(entries) == 0 {
		return nil, false
	}
	return entries, true
}

// appServerCallTimeout bounds one app-server round trip on the model path: a
// catalog or a settings write is a local call, and a server that cannot answer
// in this window is treated as one that is not there.
const appServerCallTimeout = 5 * time.Second

// containsString is the membership check for a list of thread ids.
func containsString(list []string, want string) bool {
	for _, got := range list {
		if got == want {
			return true
		}
	}
	return false
}

// codexWriterConflict reports the refusal a thread with a live writer answers.
// Codex names the conflict in its message rather than in a code, so the text is
// the fact being read.
func codexWriterConflict(err error) bool {
	return err != nil && strings.Contains(err.Error(), "active writer")
}
