package web

import (
	"context"
)

// CompactionRules is one DSH deployment's automatic-compaction policy in the
// neutral field shape: Percent is a fraction in (0, 1), AbsoluteTokens a token
// count. Zero fields mean "not set".
type CompactionRules struct {
	Percent        float64 `json:"percent,omitempty"`
	AbsoluteTokens int64   `json:"absoluteTokens,omitempty"`
}

// CompactionRules reads the compaction rules configured on the dsh-go backend.
func (c Client) CompactionRules(ctx context.Context) (CompactionRules, error) {
	var out CompactionRules
	if err := c.rpc(ctx, "compaction/rules", map[string]any{"request": map[string]any{}}, &out); err != nil {
		return CompactionRules{}, err
	}
	return out, nil
}

// SetCompactionRules replaces the backend's compaction rules. Both fields zero
// clears the setting back to the runner defaults.
func (c Client) SetCompactionRules(ctx context.Context, rules CompactionRules) (CompactionRules, error) {
	request := map[string]any{}
	if rules.Percent != 0 {
		request["percent"] = rules.Percent
	}
	if rules.AbsoluteTokens != 0 {
		request["absoluteTokens"] = rules.AbsoluteTokens
	}
	var out CompactionRules
	if err := c.rpc(ctx, "compaction/rules/set", map[string]any{"request": request}, &out); err != nil {
		return CompactionRules{}, err
	}
	return out, nil
}
