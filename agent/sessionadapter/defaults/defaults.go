// Package defaults assembles the built-in runner adapters.
//
// A consumer (eluc) asks for factories here instead of importing each runner's
// adapter package, so adding a runner is one registration in this package and
// no consumer change.
package defaults

import (
	"net/http"

	codexadapter "github.com/xhd2015/agent-pro/agent/codex/adapter"
	dshadapter "github.com/xhd2015/agent-pro/agent/dsh/adapter"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	grokadapter "github.com/xhd2015/agent-pro/agent/grok/adapter"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// Options are the machine doors a consumer owns and the built-in adapters read
// through.
//
// They are the consumer's because they are not runner facts: an HTTP transport
// may be a mocked client, a proxy or an embedded handler answered in the
// consumer's own process, and a process table may be a declared world in a test.
// A nil field leaves the adapter its live door.
type Options struct {
	// HTTP is the transport the DSH web client sends over.
	HTTP func() *http.Client
	// ListDSHLive answers one directory's DSH write leases.
	ListDSHLive func(root string) ([]dshsessions.LiveSession, error)
	// DialWebSocket opens the websocket the DSH approval listener reads. Nil dials
	// directly; a consumer that owns its network door supplies its own, so the dial
	// goes where the rest of that process' dials go.
	DialWebSocket dshadapter.ApprovalDialer
	// CreateSession answers a DSH creation with a session id without a daemon. Nil
	// creates through the client; a consumer that owns the creation door supplies
	// its own so a declared backend can answer a creation in-process.
	CreateSession func(dir string) (sessionID string, handled bool, err error)
	// SetDraft seeds a created session's composer, beside CreateSession.
	SetDraft func(sessionID, text string) (handled bool, err error)
}

// Factories returns the built-in runner adapter factories, with the optional
// caller doors applied to the runners that take them.
//
// The variadic form keeps the historical no-argument call working: a consumer
// with nothing to inject asks for the same factories it always did.
func Factories(opts ...Options) []sessionadapter.Factory {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	return []sessionadapter.Factory{
		dshadapter.NewFactory(dshadapter.Options{
			HTTP:          o.HTTP,
			ListLive:      o.ListDSHLive,
			DialWebSocket: o.DialWebSocket,
			CreateSession: o.CreateSession,
			SetDraft:      o.SetDraft,
		}),
		codexadapter.NewFactory(),
		grokadapter.NewFactory(),
	}
}
