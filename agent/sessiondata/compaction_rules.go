package sessiondata

import (
	"errors"
	"fmt"
	"math"
)

// CompactionRules is one agent runner's automatic-compaction policy, in the
// neutral vocabulary every runner adapter maps to its own settings.
//
// Zero values mean "not set": a zero field is omitted from the wire and the
// runner keeps its own default for it. Percent is a fraction of the routed
// model's context window in (0, 1) — 0.8 means 80%, not 80. AbsoluteTokens is
// an absolute token count of the measured context. When both are set either
// threshold triggers compaction, whichever comes first: the effective trigger
// is min(Percent × window, AbsoluteTokens). Both zero clears the caller's
// setting and returns the runner to its defaults.
//
// The rules belong to an agent runner instance (one Source), not to a session.
type CompactionRules struct {
	// Percent is the fraction of the model's context window at which pressure
	// triggers. 0 means unset; negative and values >= 1 are invalid.
	Percent float64 `json:"percent,omitempty"`
	// AbsoluteTokens is the absolute token count at which the measured context
	// triggers compaction. 0 means unset; negative values are invalid.
	AbsoluteTokens int64 `json:"absoluteTokens,omitempty"`
}

// ErrCompactionRulesInvalid is wrapped by every validation refusal, so a
// caller can map a rejected rule to its own input error without matching text.
var ErrCompactionRulesInvalid = errors.New("invalid compaction rules")

// Empty reports whether the rules set nothing, which clears the caller's
// setting and leaves the runner its own defaults.
func (r CompactionRules) Empty() bool {
	return r.Percent == 0 && r.AbsoluteTokens == 0
}

// ValidateCompactionRules reports whether a rule set can be handed to an
// adapter. Zero means unset and is always accepted; Percent must lie strictly
// between 0 and 1 (NaN and infinities are refused), and AbsoluteTokens must not
// be negative.
func ValidateCompactionRules(r CompactionRules) error {
	if math.IsNaN(r.Percent) || math.IsInf(r.Percent, 0) || r.Percent < 0 || r.Percent >= 1 {
		return fmt.Errorf("%w: percent must be a fraction in (0, 1) where 0.8 means 80%% (0 unsets); got %v", ErrCompactionRulesInvalid, r.Percent)
	}
	if r.AbsoluteTokens < 0 {
		return fmt.Errorf("%w: absoluteTokens must be zero or positive, where zero means unset; got %d", ErrCompactionRulesInvalid, r.AbsoluteTokens)
	}
	return nil
}
