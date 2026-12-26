package sessionadapter

import (
	"context"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SideChatForker starts a side-chat child session from the source session's
// committed conversation, in the same workspace. The child is independent of
// the source and can be prompted through the existing prompt door.
type SideChatForker interface {
	// ForkSideChat creates the child. sessionID is required; opts may be its
	// zero value. A refusal returns no session id.
	ForkSideChat(ctx context.Context, sessionID string, opts sessiondata.SideChatForkOptions) (sessiondata.SideChatForkResult, error)
}

// SideChatSupport lets an adapter declare per-source support for side-chat
// forks. dsh and dsh-go share one runner kind and one adapter; the source
// distinguishes Node dsh's optional plugin from dsh-go's builtin endpoint.
type SideChatSupport interface {
	SupportedSideChat() bool
}

// SideChatProbe answers whether this source can start a side chat now. It is
// separate from the capability bit because DSH's sidechat service is an
// optional plugin whose active state can change without the adapter being
// rebuilt.
type SideChatProbe interface {
	SideChatAvailable(ctx context.Context) (bool, error)
}

// SideChatCapabilities is one source's side-chat support declaration.
type SideChatCapabilities struct {
	// Fork reports that this source's adapter can create a side-chat child.
	Fork bool
}

// SideChatCapabilitiesOf answers what an adapter can do for its Source. An
// adapter that implements SideChatSupport declares the per-source answer;
// otherwise the interface it implements is the answer.
func SideChatCapabilitiesOf(adapter Adapter) SideChatCapabilities {
	if adapter == nil {
		return SideChatCapabilities{}
	}
	if _, ok := adapter.(SideChatForker); !ok {
		return SideChatCapabilities{}
	}
	if support, ok := adapter.(SideChatSupport); ok {
		return SideChatCapabilities{Fork: support.SupportedSideChat()}
	}
	return SideChatCapabilities{Fork: true}
}
