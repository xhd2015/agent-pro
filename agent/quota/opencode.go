package quota

import (
	"context"
	"strings"

	"github.com/xhd2015/agent-pro/agent/opencodego"
)

// OpenCodeGoSource reads the shared allowance of one OpenCode Go API key file.
type OpenCodeGoSource struct {
	BaseURL string
}

// NewOpenCodeGoSource returns a source for the given usage API root (empty uses
// the OpenCode Go default).
func NewOpenCodeGoSource(baseURL string) *OpenCodeGoSource {
	return &OpenCodeGoSource{BaseURL: baseURL}
}

// ID implements Source.
func (s *OpenCodeGoSource) ID() string { return "opencode-go" }

// Fetch implements Source. It reuses agent-pro's OpenCode Go client; the
// allowance is a percentage, so every window carries Cap=100.
func (s *OpenCodeGoSource) Fetch(ctx context.Context, account AccountRef) (Snapshot, error) {
	usage, err := opencodego.Fetch(ctx, opencodego.FetchOpts{
		TokenFile: account.TokenFile,
		BaseURL:   s.BaseURL,
	})
	if err != nil {
		if isOpenCodeAuthError(err) {
			return Snapshot{}, Auth(FetchError(s.ID(), err))
		}
		return Snapshot{}, FetchError(s.ID(), err)
	}
	if usage == nil {
		return Snapshot{}, nil
	}
	snapshot := Snapshot{
		Windows: []Window{
			openCodeWindow("5h", usage.Rolling),
			openCodeWindow("weekly", usage.Weekly),
			openCodeWindow("monthly", usage.Monthly),
		},
	}
	if exceeded, label := snapshot.AnyExceeded(); exceeded {
		snapshot.Exhausted = true
		snapshot.Reason = label + " allowance reached"
	}
	return snapshot, nil
}

func openCodeWindow(label string, meter opencodego.Meter) Window {
	percent := meter.Percent
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	status := strings.ToLower(strings.TrimSpace(meter.Status))
	exceeded := percent >= 100 || status == "exceeded" || status == "limited"
	return Window{
		Label:    label,
		Used:     float64(percent),
		Cap:      100,
		Percent:  percent,
		ResetAt:  meter.ResetTime(),
		Exceeded: exceeded,
	}
}

// isOpenCodeAuthError recognises the entitlement/auth answers the usage API
// returns. The client only keeps the rendered message, so the status and type
// are matched from it.
func isOpenCodeAuthError(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "entitlement") ||
		strings.Contains(message, "subscription required") ||
		strings.Contains(message, "unauthorized") ||
		strings.Contains(message, "invalid api key") ||
		strings.Contains(message, "(401") ||
		strings.Contains(message, "(403")
}
