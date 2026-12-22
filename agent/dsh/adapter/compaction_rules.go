package adapter

import (
	"context"
	"errors"
	"fmt"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var (
	_ sessionadapter.CompactionRulesReader  = (*Adapter)(nil)
	_ sessionadapter.CompactionRulesWriter  = (*Adapter)(nil)
	_ sessionadapter.CompactionRulesSupport = (*Adapter)(nil)
)

// SupportedCompactionRules reports whether this source's backend serves the
// compaction/rules endpoints. Only the source knows: dsh and dsh-go share this
// adapter, and Node dsh has no such endpoint.
func (a *Adapter) SupportedCompactionRules() sessionadapter.CompactionRulesCapabilities {
	return sessionadapter.CompactionRulesCapabilities{
		Read:  a.src.CompactionRules,
		Write: a.src.CompactionRules,
	}
}

// CompactionRules reads the compaction rules configured on this source's
// daemon.
func (a *Adapter) CompactionRules(ctx context.Context) (sessiondata.CompactionRules, error) {
	if !a.src.CompactionRules {
		return sessiondata.CompactionRules{}, fmt.Errorf("%w: compaction rules for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.CompactionRules{}, err
	}
	out, err := client.CompactionRules(ctx)
	if err != nil {
		return sessiondata.CompactionRules{}, dshCompactionRulesError(err, a.src.ID)
	}
	return sessiondata.CompactionRules{Percent: out.Percent, AbsoluteTokens: out.AbsoluteTokens}, nil
}

// SetCompactionRules applies the compaction rules on this source's daemon.
// Both fields zero clears the runner's configured rules back to its defaults.
func (a *Adapter) SetCompactionRules(ctx context.Context, rules sessiondata.CompactionRules) error {
	if !a.src.CompactionRules {
		return fmt.Errorf("%w: compaction rules for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	client, err := a.webClient()
	if err != nil {
		return err
	}
	_, err = client.SetCompactionRules(ctx, dshweb.CompactionRules{
		Percent:        rules.Percent,
		AbsoluteTokens: rules.AbsoluteTokens,
	})
	if err != nil {
		return dshCompactionRulesError(err, a.src.ID)
	}
	return nil
}

// dshCompactionRulesError maps the daemon's refusals onto the neutral ones: an
// older dsh-go (or a Node dsh that answered at all) reports the endpoint
// unimplemented, which is an unsupported runner rather than a failed write.
func dshCompactionRulesError(err error, sourceID string) error {
	var rpcErr *dshweb.RPCError
	if !errors.As(err, &rpcErr) {
		return err
	}
	switch rpcErr.Code {
	case "unimplemented":
		return fmt.Errorf("%w: compaction rules for %s", sessionadapter.ErrUnsupportedRunner, sourceID)
	case "gateway/bad-request":
		return fmt.Errorf("%w: %s", sessiondata.ErrCompactionRulesInvalid, rpcErr.Message)
	default:
		return err
	}
}
