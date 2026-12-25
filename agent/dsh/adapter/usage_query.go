package adapter

import (
	"context"
	"encoding/json"
	"strings"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// usageLedgerCap bounds how many sessions' folded usage records one adapter
// keeps. The ledger is derived and disposable: an evicted session is re-read
// from its log on the next query.
const usageLedgerCap = 2048

// usageLedger is one session's folded per-request calls and the log revision
// they describe. An unchanged revision answers from this record instead of
// reading the log again.
type usageLedger struct {
	revision string
	calls    []sessionusage.Call
	used     uint64
}

// UsageQuery answers the source-level usage query: every model request the
// sessions of this Source made, within q, as sessionusage.Call records in the
// report's order. It is the sessionadapter.UsageQueryReader capability.
//
// The same adapter implementation serves both dsh and dsh-go Sources: each
// instance reads only its own Source.Home, and every Source log that records
// per-request usage can answer.
func (a *Adapter) UsageQuery(ctx context.Context, q sessionusage.Query) (sessionusage.Report, error) {
	if err := ctx.Err(); err != nil {
		return sessionusage.Report{}, err
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessionusage.Report{}, err
	}
	summaries, _, err := store.ListSummaries()
	if err != nil {
		return sessionusage.Report{}, err
	}
	report := sessionusage.Report{Calls: []sessionusage.Call{}}
	for _, summary := range summaries {
		if err := ctx.Err(); err != nil {
			return sessionusage.Report{}, err
		}
		if summary.ID == "" || summary.SizeBytes == 0 {
			continue
		}
		// A session whose last write predates the window cannot hold a call
		// inside it. The final filtering is the exact q.Contains below.
		if !q.From.IsZero() && summary.UpdatedAt > 0 && summary.UpdatedAt < q.From.UnixMilli() {
			continue
		}
		calls, err := a.usageCallsForSource(ctx, store, summary.ID)
		if err != nil {
			return sessionusage.Report{}, err
		}
		for _, call := range calls {
			if q.Contains(call.At) {
				report.Calls = append(report.Calls, call)
			}
		}
	}
	sessionusage.SortCalls(report.Calls)
	return report, nil
}

// usageCallsForSource answers one session's calls. When the registry injected
// its consumer bus (the production path), the calls come from the persisted
// per-session consumer state and the bus reads only appended log bytes. Tests
// and callers without a bus keep the direct log fold below.
func (a *Adapter) usageCallsForSource(ctx context.Context, store *dshsessions.Store, sessionID string) ([]sessionusage.Call, error) {
	if a.events != nil && hasUsageCallsConsumer(a.events.Consumers()) {
		return a.usageCallsFromBus(ctx, sessionID)
	}
	return a.usageCalls(ctx, store, sessionID)
}

func hasUsageCallsConsumer(ids []string) bool {
	for _, id := range ids {
		if id == usageCallsConsumerID {
			return true
		}
	}
	return false
}

// usageCallsFromBus catches the session's fold up and reads the usage-calls
// consumer state. Sync is bounded per call, so keep going until the stream
// reports it caught up; an unchanged session is a cache hit with no log read.
func (a *Adapter) usageCallsFromBus(ctx context.Context, sessionID string) ([]sessionusage.Call, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		snap, err := a.events.Sync(sessionID)
		if err != nil {
			return nil, err
		}
		if !snap.CaughtUp {
			continue
		}
		var state usageCallsState
		if !snap.Value(usageCallsConsumerID, &state) {
			return []sessionusage.Call{}, nil
		}
		calls := make([]sessionusage.Call, 0, len(state.Calls))
		for _, rec := range state.Calls {
			calls = append(calls, rec.call(sessionID))
		}
		return calls, nil
	}
}

// usageCalls answers one session's folded calls, reusing the ledger when the
// log revision is unchanged.
func (a *Adapter) usageCalls(ctx context.Context, store *dshsessions.Store, sessionID string) ([]sessionusage.Call, error) {
	revision, hasRevision := store.Revision(sessionID)
	if hasRevision {
		if calls, ok := a.cachedUsageCalls(sessionID, revision); ok {
			return calls, nil
		}
	}
	calls, err := readUsageCalls(ctx, store, sessionID)
	if err != nil {
		return nil, err
	}
	if hasRevision {
		a.storeUsageCalls(sessionID, revision, calls)
	}
	return calls, nil
}

func (a *Adapter) cachedUsageCalls(sessionID, revision string) ([]sessionusage.Call, bool) {
	a.usageMu.Lock()
	defer a.usageMu.Unlock()
	ledger := a.usageLedgers[sessionID]
	if ledger == nil || ledger.revision != revision {
		return nil, false
	}
	a.usageClock++
	ledger.used = a.usageClock
	return ledger.calls, true
}

func (a *Adapter) storeUsageCalls(sessionID, revision string, calls []sessionusage.Call) {
	a.usageMu.Lock()
	defer a.usageMu.Unlock()
	if a.usageLedgers == nil {
		a.usageLedgers = map[string]*usageLedger{}
	}
	if _, exists := a.usageLedgers[sessionID]; !exists && len(a.usageLedgers) >= usageLedgerCap {
		oldestID := ""
		var oldestUsed uint64
		first := true
		for id, ledger := range a.usageLedgers {
			if first || ledger.used < oldestUsed {
				oldestID, oldestUsed, first = id, ledger.used, false
			}
		}
		delete(a.usageLedgers, oldestID)
	}
	a.usageClock++
	a.usageLedgers[sessionID] = &usageLedger{revision: revision, calls: calls, used: a.usageClock}
}

// usageInterest selects the event types the usage fold reads. The reader drops
// every other row's payload, so a log of tool arguments is not decoded here.
func usageInterest(typ string) bool {
	switch typ {
	case "assistant/message", "model/selection", "request/header", "session/end-seed":
		return true
	}
	return false
}

// readUsageCalls folds one DSH session log into its per-request usage calls.
//
// A call is one completed assistant message carrying usage; provider and model
// come from the message's own source, falling back to the latest
// model/selection or request/header in the log. An inherited seed marker
// (session/end-seed with inherited:true) drops the calls copied from the
// session it was seeded from; a bare marker (a resume) does not.
func readUsageCalls(ctx context.Context, store *dshsessions.Store, sessionID string) ([]sessionusage.Call, error) {
	var calls []sessionusage.Call
	lastProvider, lastModel := "", ""
	from := int64(0)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := store.ReadLog(sessionID, dshsessions.ReadLogOptions{
			From: from, MaxEvents: 4000, Interest: usageInterest,
		})
		if err != nil {
			return nil, err
		}
		if batch.Rewound {
			// The artifact shrank under us (a new format generation): restart.
			calls = calls[:0]
			lastProvider, lastModel = "", ""
			from = 0
			continue
		}
		for _, event := range batch.Events {
			switch event.Type {
			case "model/selection":
				var data struct {
					Provider string `json:"provider"`
					Model    string `json:"model"`
				}
				if json.Unmarshal(event.Data, &data) == nil {
					if p := strings.TrimSpace(data.Provider); p != "" {
						lastProvider = p
					}
					if m := strings.TrimSpace(data.Model); m != "" {
						lastModel = m
					}
				}
			case "request/header":
				var data struct {
					Header struct {
						Config struct {
							Provider string `json:"provider"`
							Model    string `json:"model"`
						} `json:"config"`
					} `json:"header"`
				}
				if json.Unmarshal(event.Data, &data) == nil {
					if p := strings.TrimSpace(data.Header.Config.Provider); p != "" {
						lastProvider = p
					}
					if m := strings.TrimSpace(data.Header.Config.Model); m != "" {
						lastModel = m
					}
				}
			case "session/end-seed":
				var data struct {
					Inherited bool `json:"inherited"`
				}
				if json.Unmarshal(event.Data, &data) == nil && data.Inherited {
					calls = calls[:0]
				}
			case "assistant/message":
				if call, ok := usageCallFromAssistantMessage(event, sessionID, lastProvider, lastModel); ok {
					calls = append(calls, call)
				}
			}
		}
		// A torn tail is a frame the writer is still filling; the next query
		// sees it through a new revision. This pass ends here.
		if batch.Done || batch.Next <= from {
			break
		}
		from = batch.Next
	}
	return calls, nil
}

// dshUsageCounts is one assistant message's reported usage.
type dshUsageCounts struct {
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
}

// usageCallFromAssistantMessage projects one assistant/message event onto a
// Call. Usage is read from the flat object or, as older logs spell it, under
// the message; a row without usage (or with all-zero usage) is not a call.
func usageCallFromAssistantMessage(event dshsessions.LogEvent, sessionID, fallbackProvider, fallbackModel string) (sessionusage.Call, bool) {
	rec, ok := usageCallRecordFromPayload(event.Data, event.Time, fallbackProvider, fallbackModel)
	if !ok {
		return sessionusage.Call{}, false
	}
	return rec.call(sessionID), true
}

func (u dshUsageCounts) empty() bool {
	return u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadTokens == 0 && u.CacheWriteTokens == 0
}
