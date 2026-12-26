package adapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var (
	_ sessionadapter.SideChatForker  = (*Adapter)(nil)
	_ sessionadapter.SideChatSupport = (*Adapter)(nil)
	_ sessionadapter.SideChatProbe   = (*Adapter)(nil)
)

const (
	sideChatPluginModule  = "@deepseek-ai/dsh-client-ui-sidechat"
	sideChatPluginEntryID = "ui-sidechat"
)

// SupportedSideChat reports whether this source's backend can host a side-chat
// fork at all. Node dsh can, subject to its optional sidechat plugin being
// active; dsh-go serves sidechat itself once upgraded. The caller sets
// Source.SideChat because both backends share this adapter.
func (a *Adapter) SupportedSideChat() bool {
	return a.src.SideChat
}

// SideChatAvailable reports whether the running DSH instance can start a side
// chat now. A builtin source (dsh-go) is available as soon as its source
// declares support; the binary is upgraded in sync with eluc. Node dsh reads
// the host's pluginInventory/list snapshot and matches the plugin's host half
// (`@deepseek-ai/dsh-client-ui-sidechat`) by module name or profile row id.
//
// A missing inventory RPC or an unreadable plugin entry is "not available",
// not a transport error: a host that cannot answer the probe must not make a
// caller believe a side-chat fork would succeed. Context cancellation is kept
// as the one error worth surfacing.
func (a *Adapter) SideChatAvailable(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !a.src.SideChat {
		return false, nil
	}
	if a.src.SideChatBuiltin {
		return true, nil
	}
	client, err := a.webClient()
	if err != nil {
		return false, err
	}
	inventory, err := client.PluginInventory(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, ctxErr
		}
		return false, nil
	}
	for _, entry := range inventory.Entries {
		if entry.ModuleName != sideChatPluginModule && entry.EntryID != sideChatPluginEntryID {
			continue
		}
		if entry.Enabled && entry.FiberPhase == "active" {
			return true, nil
		}
	}
	return false, nil
}

// ForkSideChat asks the DSH sidechat host service to fork a side conversation
// from sessionID. sessionID is required; opts.TitlePrefix is forwarded when
// non-empty. The DSH host chooses the cut, marks the child as a side
// conversation, inherits the source's committed context and leaves the source
// usable.
func (a *Adapter) ForkSideChat(ctx context.Context, sessionID string, opts sessiondata.SideChatForkOptions) (sessiondata.SideChatForkResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.SideChatForkResult{}, fmt.Errorf("%w: source session is required", sessiondata.ErrSideChatSourceMissing)
	}
	if !a.src.SideChat {
		return sessiondata.SideChatForkResult{}, fmt.Errorf("%w: side chat is not supported for source %s", sessiondata.ErrSideChatUnavailable, a.src.ID)
	}
	available, err := a.SideChatAvailable(ctx)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return sessiondata.SideChatForkResult{}, ctxErr
		}
		return sessiondata.SideChatForkResult{}, fmt.Errorf("%w: %v", sessiondata.ErrSideChatUnavailable, err)
	}
	if !available {
		return sessiondata.SideChatForkResult{}, fmt.Errorf("%w: the DSH sidechat service is not active", sessiondata.ErrSideChatUnavailable)
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.SideChatForkResult{}, err
	}
	child, err := client.ForkSideChat(ctx, sessionID, opts.TitlePrefix)
	if err != nil {
		return sessiondata.SideChatForkResult{}, sideChatForkRefusal(err)
	}
	if strings.TrimSpace(child) == "" {
		return sessiondata.SideChatForkResult{}, fmt.Errorf("%w: DSH sidechat/fork returned no session ID", sessiondata.ErrSideChatUnavailable)
	}
	return sessiondata.SideChatForkResult{SessionID: child}, nil
}

// sideChatForkRefusal maps the DSH host's own sidechat refusal codes onto the
// neutral errors. Unknown codes remain typed refusals, as in the other DSH
// actions, so a caller does not mistake them for a transport failure.
func sideChatForkRefusal(err error) error {
	return dshRefusal(err, map[string]error{
		"session/not-found":        sessiondata.ErrSideChatSourceMissing,
		"gateway/bad-request":      sessiondata.ErrSideChatSourceUnsupported,
		"session/fork-unavailable": sessiondata.ErrSideChatNotStarted,
		"gateway/cancelled":        sessiondata.ErrSideChatUnavailable,
	})
}
