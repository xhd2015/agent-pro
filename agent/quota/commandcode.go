package quota

import (
	"context"
	"errors"

	agentcc "github.com/xhd2015/agent-pro/agent/commandcode"
)

// CommandCodeSource reads the credit balance and 5h/weekly windows of one
// Command Code credential directory.
type CommandCodeSource struct {
	BaseURL string
}

// NewCommandCodeSource returns a source for the given API root (empty uses the
// Command Code default).
func NewCommandCodeSource(baseURL string) *CommandCodeSource {
	return &CommandCodeSource{BaseURL: baseURL}
}

// ID implements Source.
func (s *CommandCodeSource) ID() string { return "commandcode" }

// Fetch implements Source. It reuses agent-pro's Command Code client, so the
// proxy and every other consumer read the same payload through the same code.
func (s *CommandCodeSource) Fetch(ctx context.Context, account AccountRef) (Snapshot, error) {
	client, err := agentcc.NewClient(account.Home, s.BaseURL)
	if err != nil {
		return Snapshot{}, Auth(FetchError(s.ID(), err))
	}
	credits, err := client.Credits(ctx, "")
	if err != nil {
		var apiErr *agentcc.APIError
		if errors.As(err, &apiErr) && apiErr.Unauthorized() {
			return Snapshot{}, Auth(FetchError(s.ID(), err))
		}
		return Snapshot{}, FetchError(s.ID(), err)
	}
	return snapshotFromCommandCode(credits), nil
}

// snapshotFromCommandCode maps the provider payload to the neutral Snapshot.
// It is exported to tests through this file only.
func snapshotFromCommandCode(credits *agentcc.Credits) Snapshot {
	if credits == nil {
		return Snapshot{}
	}
	total := credits.Credits.MonthlyCredits + credits.Credits.PurchasedCredits + credits.Credits.FreeCredits
	snapshot := Snapshot{Balance: &Balance{Remaining: total, Total: total}}
	if credits.WindowLimits == nil {
		return snapshot
	}
	limits := credits.WindowLimits
	snapshot.Windows = []Window{
		commandCodeWindow("5h", limits.FiveHour),
		commandCodeWindow("weekly", limits.Weekly),
	}
	if limits.Exceeded.Any {
		snapshot.Exhausted = true
		if limits.Exceeded.Window != "" {
			snapshot.Reason = limits.Exceeded.Window + " limit reached"
		} else {
			snapshot.Reason = "limit reached"
		}
	}
	return snapshot
}

func commandCodeWindow(label string, span *agentcc.WindowSpan) Window {
	if span == nil {
		return Window{Label: label}
	}
	return Window{
		Label:    label,
		Used:     span.Used,
		Cap:      span.Cap,
		Percent:  PercentOf(span.Used, span.Cap),
		ResetAt:  UnixMillis(span.ResetAt),
		Exceeded: span.Exceeded,
	}
}
