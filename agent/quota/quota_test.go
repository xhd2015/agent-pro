package quota

import (
	"errors"
	"testing"
	"time"

	agentcc "github.com/xhd2015/agent-pro/agent/commandcode"
	"github.com/xhd2015/agent-pro/agent/opencodego"
)

func TestSnapshotFromCommandCodeMapsWindowsAndBalance(t *testing.T) {
	reset := float64(time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixMilli())
	snapshot := snapshotFromCommandCode(&agentcc.Credits{
		Credits: agentcc.CreditBalance{MonthlyCredits: 20, PurchasedCredits: 5, FreeCredits: 1},
		WindowLimits: &agentcc.WindowLimits{
			FiveHour: &agentcc.WindowSpan{Used: 5, Cap: 50, ResetAt: reset},
			Weekly:   &agentcc.WindowSpan{Used: 10, Cap: 40, ResetAt: reset, Exceeded: true},
			Exceeded: agentcc.WindowExceeded{Any: true, Window: "weekly"},
		},
	})
	if snapshot.Balance == nil || snapshot.Balance.Remaining != 26 || snapshot.Balance.Total != 26 {
		t.Fatalf("balance = %+v", snapshot.Balance)
	}
	if len(snapshot.Windows) != 2 || snapshot.Windows[0].Label != "5h" || snapshot.Windows[1].Label != "weekly" {
		t.Fatalf("windows = %+v", snapshot.Windows)
	}
	if got := snapshot.Remaining("5h"); got != 0.9 {
		t.Fatalf("5h remaining = %v", got)
	}
	if !snapshot.Exhausted || snapshot.Reason != "weekly limit reached" {
		t.Fatalf("exhausted = %v reason=%q", snapshot.Exhausted, snapshot.Reason)
	}
	if snapshot.Windows[1].ResetAt.IsZero() {
		t.Fatal("weekly reset not mapped")
	}
}

func TestCommandCodeUnknownBalanceIsNil(t *testing.T) {
	snapshot := snapshotFromCommandCode(&agentcc.Credits{})
	if snapshot.Balance == nil || snapshot.Balance.Remaining != 0 {
		t.Fatalf("zero balance should still be known: %+v", snapshot.Balance)
	}
	if snapshot.Exhausted {
		t.Fatal("a plan without window limits is not exhausted")
	}
}

func TestOpenCodeWindowsArePercentBased(t *testing.T) {
	snapshot := Snapshot{Windows: []Window{
		openCodeWindow("5h", opencodego.Meter{Status: "ok", Percent: 18, ResetsAt: "2026-11-23T15:00:00.000Z"}),
		openCodeWindow("weekly", opencodego.Meter{Status: "ok", Percent: 41}),
		openCodeWindow("monthly", opencodego.Meter{Status: "ok", Percent: 32}),
	}}
	if len(snapshot.Windows) != 3 {
		t.Fatalf("windows = %+v", snapshot.Windows)
	}
	if snapshot.Windows[0].Cap != 100 || snapshot.Windows[0].Percent != 18 {
		t.Fatalf("5h = %+v", snapshot.Windows[0])
	}
	if !snapshot.Windows[0].ResetAt.Equal(time.Date(2026, 11, 23, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("reset = %s", snapshot.Windows[0].ResetAt)
	}
	if exceeded, _ := snapshot.AnyExceeded(); exceeded {
		t.Fatal("healthy allowance reported exhausted")
	}
}

func TestOpenCodeExhaustedWindow(t *testing.T) {
	snapshot := Snapshot{Windows: []Window{
		openCodeWindow("5h", opencodego.Meter{Status: "ok", Percent: 100}),
		openCodeWindow("monthly", opencodego.Meter{Status: "ok", Percent: 20}),
	}}
	if exceeded, label := snapshot.AnyExceeded(); !exceeded || label != "5h" {
		t.Fatalf("exceeded=%v label=%q", exceeded, label)
	}
}

func TestOpenCodeAuthErrorRecognition(t *testing.T) {
	if !isOpenCodeAuthError(errors.New("OpenCode usage: OpenCode Go subscription required. (EntitlementError 403)")) {
		t.Fatal("entitlement error not recognised")
	}
	if isOpenCodeAuthError(errors.New("OpenCode usage: network error")) {
		t.Fatal("network error misread as auth")
	}
}

func TestWindowRemainingClamps(t *testing.T) {
	if got := (Window{Used: 150, Cap: 100}).Remaining(); got != 0 {
		t.Fatalf("overspent remaining = %v", got)
	}
	if got := (Window{Percent: 25}).Remaining(); got != 0.75 {
		t.Fatalf("percent remaining = %v", got)
	}
	if got := (Window{}).Remaining(); got != 1 {
		t.Fatalf("empty remaining = %v", got)
	}
}
