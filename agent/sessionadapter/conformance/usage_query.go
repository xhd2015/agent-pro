package conformance

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// UsageQueryOptions describes the adapter under test for the usage query
// contract. The fixture is expected to be static (seeded by the adapter's own
// test); a live home may append later calls between two reads, which the
// repeated-query check tolerates but nothing else promises.
type UsageQueryOptions struct {
	// Adapter is the adapter under test. It must implement UsageQueryReader.
	Adapter sessionadapter.Adapter
}

// UsageQueryCheck is one property of the usage query contract. Run answers a
// nil error when the adapter honours it and a description of the violation
// when it does not.
type UsageQueryCheck struct {
	Name string
	Run  func(t *testing.T, opts UsageQueryOptions) error
}

// UsageQueryChecks returns the properties a UsageQueryReader must honour, in
// the order a caller meets them.
func UsageQueryChecks() []UsageQueryCheck {
	return []UsageQueryCheck{
		{"AllCallsAreOrdered", allCallsAreOrdered},
		{"EveryCallIsWellFormed", everyCallIsWellFormed},
		{"EmptyWindowIsEmpty", emptyWindowIsEmpty},
		{"RangeIsHonoured", rangeIsHonoured},
		{"RepeatedQueryKeepsPrefix", repeatedQueryKeepsPrefix},
	}
}

// UsageQueryConformance drives one adapter through every property of the
// usage query contract.
func UsageQueryConformance(t *testing.T, opts UsageQueryOptions) {
	t.Helper()
	for _, check := range UsageQueryChecks() {
		t.Run(check.Name, func(t *testing.T) {
			err := check.Run(t, opts)
			if errors.Is(err, ErrNotImplemented) {
				t.Skip(err)
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func usageQueryReader(opts UsageQueryOptions) (sessionadapter.UsageQueryReader, error) {
	if opts.Adapter == nil {
		return nil, fmt.Errorf("no adapter")
	}
	reader, ok := opts.Adapter.(sessionadapter.UsageQueryReader)
	if !ok {
		return nil, ErrNotImplemented
	}
	return reader, nil
}

func usageQueryCalls(r sessionadapter.UsageQueryReader, q sessionusage.Query) ([]sessionusage.Call, error) {
	report, err := r.UsageQuery(context.Background(), q)
	if err != nil {
		return nil, fmt.Errorf("usage query %+v: %w", q, err)
	}
	return report.Calls, nil
}

// callOrder is the report's order: (At, SessionID, Provider, Model).
func callOrder(a, b sessionusage.Call) int {
	if !a.At.Equal(b.At) {
		if a.At.Before(b.At) {
			return -1
		}
		return 1
	}
	for _, pair := range [][2]string{
		{a.SessionID, b.SessionID},
		{a.Provider, b.Provider},
		{a.Model, b.Model},
	} {
		if pair[0] != pair[1] {
			if pair[0] < pair[1] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func sameCall(a, b sessionusage.Call) bool {
	return a.At.Equal(b.At) &&
		a.SessionID == b.SessionID &&
		a.Provider == b.Provider &&
		a.Model == b.Model &&
		a.InputTokens == b.InputTokens &&
		a.OutputTokens == b.OutputTokens &&
		a.CacheReadTokens == b.CacheReadTokens &&
		a.CacheWriteTokens == b.CacheWriteTokens &&
		a.TotalTokens == b.TotalTokens
}

// allCallsAreOrdered: every answer keeps the report's one order, so two runs
// and two consumers cannot disagree about the sequence.
func allCallsAreOrdered(_ *testing.T, opts UsageQueryOptions) error {
	reader, err := usageQueryReader(opts)
	if err != nil {
		return err
	}
	calls, err := usageQueryCalls(reader, sessionusage.Query{})
	if err != nil {
		return err
	}
	for i := 1; i < len(calls); i++ {
		if callOrder(calls[i-1], calls[i]) > 0 {
			return fmt.Errorf("calls out of order at %d: %+v before %+v", i, calls[i-1], calls[i])
		}
	}
	return nil
}

// everyCallIsWellFormed: each record is a complete, positive, additive call.
func everyCallIsWellFormed(_ *testing.T, opts UsageQueryOptions) error {
	reader, err := usageQueryReader(opts)
	if err != nil {
		return err
	}
	calls, err := usageQueryCalls(reader, sessionusage.Query{})
	if err != nil {
		return err
	}
	for i, c := range calls {
		if c.At.IsZero() {
			return fmt.Errorf("call %d has no time", i)
		}
		if c.SessionID == "" {
			return fmt.Errorf("call %d has no session id", i)
		}
		if c.InputTokens < 0 || c.OutputTokens < 0 || c.CacheReadTokens < 0 || c.CacheWriteTokens < 0 {
			return fmt.Errorf("call %d has a negative token field: %+v", i, c)
		}
		sum := c.InputTokens + c.OutputTokens + c.CacheReadTokens + c.CacheWriteTokens
		if c.TotalTokens != sum {
			return fmt.Errorf("call %d TotalTokens=%d, want the four components' sum %d", i, c.TotalTokens, sum)
		}
		if c.TotalTokens <= 0 {
			return fmt.Errorf("call %d has no usage: %+v", i, c)
		}
	}
	return nil
}

// emptyWindowIsEmpty: a zero-width window is valid and answers nothing.
func emptyWindowIsEmpty(_ *testing.T, opts UsageQueryOptions) error {
	reader, err := usageQueryReader(opts)
	if err != nil {
		return err
	}
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	calls, err := usageQueryCalls(reader, sessionusage.Query{From: at, To: at})
	if err != nil {
		return err
	}
	if len(calls) != 0 {
		return fmt.Errorf("window [%s, %s) answered %d calls", at.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano), len(calls))
	}
	return nil
}

// rangeIsHonoured: answers contain only calls inside the window, and windows
// partition the all-time answer.
func rangeIsHonoured(_ *testing.T, opts UsageQueryOptions) error {
	reader, err := usageQueryReader(opts)
	if err != nil {
		return err
	}
	all, err := usageQueryCalls(reader, sessionusage.Query{})
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return nil
	}
	minAt, maxAt := all[0].At, all[0].At
	for _, c := range all[1:] {
		if c.At.Before(minAt) {
			minAt = c.At
		}
		if c.At.After(maxAt) {
			maxAt = c.At
		}
	}
	mid := minAt.Add(maxAt.Sub(minAt) / 2)

	queries := []struct {
		name string
		q    sessionusage.Query
	}{
		{"from-min-to-mid", sessionusage.Query{From: minAt, To: mid}},
		{"to-mid", sessionusage.Query{To: mid}},
		{"from-mid", sessionusage.Query{From: mid}},
		{"from-mid-to-max", sessionusage.Query{From: mid, To: maxAt}},
		{"from-max", sessionusage.Query{From: maxAt}},
		{"to-min", sessionusage.Query{To: minAt}},
	}
	counts := map[string]int{}
	for _, item := range queries {
		calls, err := usageQueryCalls(reader, item.q)
		if err != nil {
			return err
		}
		for i, c := range calls {
			if !item.q.Contains(c.At) {
				return fmt.Errorf("%s returned call %d at %s outside the window [%s, %s)",
					item.name, i, c.At.Format(time.RFC3339Nano),
					formatBound(item.q.From), formatBound(item.q.To))
			}
		}
		counts[item.name] = len(calls)
	}
	// [min, mid) and [mid, unbounded) partition everything from min on, and
	// all calls are >= min: together they are the whole answer.
	if got := counts["from-min-to-mid"] + counts["from-mid"]; got != len(all) {
		return fmt.Errorf("[min, mid) + [mid, inf) returned %d calls, want the all-time answer %d", got, len(all))
	}
	// (unbounded, mid) and [mid, unbounded) partition the whole answer too.
	if got := counts["to-mid"] + counts["from-mid"]; got != len(all) {
		return fmt.Errorf("(-inf, mid) + [mid, inf) returned %d calls, want the all-time answer %d", got, len(all))
	}
	if counts["to-min"] != 0 {
		return fmt.Errorf("(-inf, min) returned %d calls: nothing exists before the earliest call", counts["to-min"])
	}
	wantMax := 0
	for _, c := range all {
		if !c.At.Before(maxAt) {
			wantMax++
		}
	}
	if counts["from-max"] != wantMax {
		return fmt.Errorf("[max, inf) returned %d calls, want %d", counts["from-max"], wantMax)
	}
	return nil
}

func formatBound(t time.Time) string {
	if t.IsZero() {
		return "-inf"
	}
	return t.Format(time.RFC3339Nano)
}

// repeatedQueryKeepsPrefix: a second read of the same query never rewrites an
// answer it already gave. It may only append calls past the last one (a live
// log grew between the reads).
func repeatedQueryKeepsPrefix(_ *testing.T, opts UsageQueryOptions) error {
	reader, err := usageQueryReader(opts)
	if err != nil {
		return err
	}
	first, err := usageQueryCalls(reader, sessionusage.Query{})
	if err != nil {
		return err
	}
	second, err := usageQueryCalls(reader, sessionusage.Query{})
	if err != nil {
		return err
	}
	if len(second) < len(first) {
		return fmt.Errorf("second read lost %d calls (%d -> %d)", len(first)-len(second), len(first), len(second))
	}
	for i := range first {
		if !sameCall(first[i], second[i]) {
			return fmt.Errorf("second read rewrote call %d: %+v -> %+v", i, first[i], second[i])
		}
	}
	if len(second) > len(first) && len(first) > 0 {
		last := first[len(first)-1].At
		for i := len(first); i < len(second); i++ {
			if second[i].At.Before(last) {
				return fmt.Errorf("second read inserted call %d at %s before the previous last call at %s",
					i, second[i].At.Format(time.RFC3339Nano), last.Format(time.RFC3339Nano))
			}
		}
	}
	return nil
}
