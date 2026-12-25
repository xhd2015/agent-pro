// Package defaults assembles the built-in runner adapters.
//
// A consumer (eluc) asks for factories here instead of importing each runner's
// adapter package, so adding a runner is one registration in this package and
// no consumer change.
package defaults

import (
	"context"
	"net/http"

	claudeadapter "github.com/xhd2015/agent-pro/agent/claude/adapter"
	codexadapter "github.com/xhd2015/agent-pro/agent/codex/adapter"
	dshadapter "github.com/xhd2015/agent-pro/agent/dsh/adapter"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	grokadapter "github.com/xhd2015/agent-pro/agent/grok/adapter"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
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
	//
	// It is the neutral dialer shape, so a consumer supplies it without importing
	// the DSH questions package.
	DialWebSocket sessionadapter.ApprovalDialer
	// CreateSession answers a DSH creation with a session id without a daemon. Nil
	// creates through the client; a consumer that owns the creation door supplies
	// its own so a declared backend can answer a creation in-process.
	CreateSession func(dir string) (sessionID string, handled bool, err error)
	// SetDraft seeds a created session's composer, beside CreateSession.
	SetDraft func(sessionID, text string) (handled bool, err error)
	// CompactIntoNew answers a DSH compacted reset with a new session id
	// without a daemon, on the same per-call terms as CreateSession.
	CompactIntoNew func(sessionID string) (newSessionID string, handled bool, err error)
	// DSHEndpoint resolves one DSH source's address, for a caller whose
	// configuration can refuse to name one. Nil uses the source's own Endpoint.
	DSHEndpoint func(src sessiondata.Source) (sessiondata.Endpoint, error)
	// OpenBrowser opens a session's page, for a caller that owns its launch door.
	OpenBrowser func(rawURL, browser string) error
	// CodexVersion answers the Codex CLI version a source's home runs, for a
	// host that answers it from its own world (a test declaring which build it
	// speaks for). Nil lets the adapter run `codex --version` itself.
	//
	// It gates the Codex capabilities that depend on the build: compaction
	// rules, and the queue / steer surface the app-server grew.
	CodexVersion func(ctx context.Context) (string, error)
	// LLMProxyModels reads the host's integrated llm-proxy model list, for the
	// adapters that can be bridged onto it.
	//
	// The host owns this door because the proxy is its own service: the address,
	// the endpoints and the timeout are the host's, and a host with no proxy
	// leaves it nil -- which a bridged adapter answers with
	// sessiondata.ErrLLMProxyNotConfigured rather than by silently listing less.
	LLMProxyModels func(ctx context.Context) (sessiondata.LLMProxyModelListing, error)
	// SessionTransferDir is the directory the DSH adapter records file-level
	// session transfer progress/idempotency entries in. Empty keeps them in
	// memory only.
	SessionTransferDir string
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
			HTTP:           o.HTTP,
			ListLive:       o.ListDSHLive,
			DialWebSocket:  approvalDialerFor(o.DialWebSocket),
			CreateSession:  o.CreateSession,
			SetDraft:       o.SetDraft,
			CompactIntoNew: o.CompactIntoNew,
			Endpoint:       o.DSHEndpoint,
			OpenBrowser:    o.OpenBrowser,
			TransferDir:    o.SessionTransferDir,
		}),
		codexadapter.NewFactory(codexadapter.Options{LLMProxyModels: o.LLMProxyModels, CodexVersion: o.CodexVersion}),
		grokadapter.NewFactory(),
		claudeadapter.NewFactory(),
	}
}

// approvalDialerFor narrows the neutral dialer to the shape the DSH adapter's
// approval listener takes. The two interfaces have the same methods; the
// conversion exists so a consumer never imports the runner's questions package.
func approvalDialerFor(dial sessionadapter.ApprovalDialer) dshadapter.ApprovalDialer {
	if dial == nil {
		return nil
	}
	return func(ctx context.Context, rawURL string, header http.Header) (dshadapter.ApprovalConn, error) {
		conn, err := dial(ctx, rawURL, header)
		if err != nil {
			return nil, err
		}
		return conn, nil
	}
}
