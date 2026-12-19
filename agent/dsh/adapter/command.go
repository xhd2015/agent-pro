package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// ExecuteCommand runs one slash command line in a DSH session through its
// daemon's commands/execute.
//
// The optional model suggestion is sent only when this source declares its
// backend accepts it (Source.CommandModelSelection): dsh-go takes
// `modelSelection`, while Node dsh validates command arguments strictly and
// rejects the unknown field before dispatch. An unsupported suggestion is
// dropped, not an error — it is advisory, and the command still runs as before.
func (a *Adapter) ExecuteCommand(ctx context.Context, sessionID string, cmd sessiondata.Command) (sessiondata.CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.CommandResult{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	line := strings.TrimSpace(cmd.Line)
	if sessionID == "" {
		return sessiondata.CommandResult{}, fmt.Errorf("session is required")
	}
	if line == "" {
		return sessiondata.CommandResult{}, fmt.Errorf("command line is required")
	}
	if !strings.HasPrefix(line, "/") {
		return sessiondata.CommandResult{}, fmt.Errorf("command line must start with /")
	}
	var suggestion *sessiondata.ModelSelection
	if cmd.Model != nil {
		provider := strings.TrimSpace(cmd.Model.Provider)
		model := strings.TrimSpace(cmd.Model.Model)
		effort := strings.TrimSpace(cmd.Model.ReasoningEffort)
		switch {
		case provider == "" && model == "":
			// An empty suggestion is no suggestion.
		case provider == "" || model == "":
			return sessiondata.CommandResult{}, fmt.Errorf("a command model suggestion needs both provider and model")
		default:
			suggestion = &sessiondata.ModelSelection{Provider: provider, Model: model, ReasoningEffort: effort}
		}
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.CommandResult{}, err
	}
	var wireModel *dshweb.ModelSelection
	if suggestion != nil && a.src.CommandModelSelection {
		wireModel = &dshweb.ModelSelection{
			Provider:        suggestion.Provider,
			Model:           suggestion.Model,
			ReasoningEffort: suggestion.ReasoningEffort,
		}
	}
	out, err := client.ExecuteCommand(ctx, sessionID, line, wireModel)
	if err != nil {
		return sessiondata.CommandResult{}, dshCommandError(err)
	}
	return sessiondata.CommandResult{
		CommandID:      out.CommandID,
		Kind:           out.Result.Kind,
		Text:           out.Result.Text,
		SourceEventSeq: out.Result.SourceEventSeq,
	}, nil
}

// SupportsCommandModelSelection reports whether this source's command backend
// accepts the optional modelSelection field. It is the source's declaration,
// not a property of the shared DSH adapter.
func (a *Adapter) SupportsCommandModelSelection() bool {
	return a.src.CommandModelSelection
}

// dshCommandPreDispatchCodes are the gateway codes that prove nothing was
// dispatched: the gateway refused the call, or the access check did. An explicit
// list, not a prefix — gateway/internal and gateway/result-invalid can arrive
// after a handler ran and wrote its command row.
var dshCommandPreDispatchCodes = map[string]bool{
	"gateway/bad-request":            true,
	"gateway/ambiguous-endpoint":     true,
	"gateway/arguments-invalid":      true,
	"gateway/binding-invalid":        true,
	"gateway/context-failed":         true,
	"gateway/context-not-found":      true,
	"gateway/context-unavailable":    true,
	"gateway/definition-unavailable": true,
	"gateway/input-invalid":          true,
	"gateway/interactions-forbidden": true,
	"gateway/invocation-unavailable": true,
	"gateway/lookup-failed":          true,
	"gateway/lookup-not-found":       true,
	"gateway/lookup-unavailable":     true,
	"gateway/method-unavailable":     true,
	"gateway/peer-disposed":          true,
	"gateway/protocol":               true,
	"gateway/provider-mismatch":      true,
	"gateway/service-unavailable":    true,
	"gateway/signature-invalid":      true,
	"gateway/uplink-overflow":        true,
	"remote-access/denied":           true,
}

// dshCommandError turns the daemon's refusal into the neutral words a caller
// acts on. A code that proves nothing was dispatched becomes
// sessiondata.ErrCommandRefused; any other RPC or transport failure stays a
// plain error because its outcome is unknown.
func dshCommandError(err error) error {
	if errors.Is(err, dshweb.ErrCommandUnknown) {
		return sessiondata.ErrCommandUnknown
	}
	var rpcErr *dshweb.RPCError
	if errors.As(err, &rpcErr) {
		code := strings.TrimSpace(rpcErr.Code)
		if dshCommandPreDispatchCodes[code] {
			if message := strings.TrimSpace(rpcErr.Message); message != "" {
				return fmt.Errorf("%w (%s): %s", sessiondata.ErrCommandRefused, code, message)
			}
			return fmt.Errorf("%w (%s)", sessiondata.ErrCommandRefused, code)
		}
		return fmt.Errorf("the session refused the command: %s", code)
	}
	return err
}
