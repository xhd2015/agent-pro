package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.CompactionSummaryReader = (*Adapter)(nil)

const (
	// compactionItemPageLimit and compactionItemScanPages bound the item-store
	// search for one compaction item. A thread's newest items answer first; the
	// bound keeps an unexpectedly absent item from turning one summary read
	// into an unbounded scan.
	compactionItemPageLimit = 100
	compactionItemScanPages = 20
)

// CompactionSummary answers one compaction fold's summary text from the
// rollout Codex wrote for the session.
//
// The app-server's contextCompaction item carries only the fact and identity
// of a fold, so the address it hands out is the item id. The text lives in the
// rollout's top-level `compacted` row: an exact match on a recorded
// compaction_response_id answers without asking the item store, and otherwise
// the item's own timestamps pick the nearest recorded fold. A fold with no
// recorded text is Unavailable rather than an empty file.
func (a *Adapter) CompactionSummary(ctx context.Context, sessionID string, address sessiondata.CompactionAddress) (sessiondata.CompactionSummary, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.CompactionSummary{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.CompactionSummary{}, fmt.Errorf("session is required")
	}
	if err := sessionadapter.ValidateCompactionAddress(address); err != nil {
		return sessiondata.CompactionSummary{}, err
	}
	records, err := codexsessions.CompactionSummaries(a.src.Home, sessionID)
	if err != nil {
		if errors.Is(err, codexsessions.ErrSessionNotFound) {
			return sessiondata.CompactionSummary{}, fmt.Errorf("%w: %s", sessiondata.ErrCompactionSummaryNotFound, sessionID)
		}
		return sessiondata.CompactionSummary{}, err
	}

	compactionID := strings.TrimSpace(string(address.CompactionID))
	if compactionID != "" {
		for _, record := range records {
			if record.ResponseID != "" && record.ResponseID == compactionID {
				return compactionSummaryFrom(record)
			}
		}
		entry, found, err := a.findContextCompactionItem(ctx, sessionID, compactionID)
		if err != nil {
			return sessiondata.CompactionSummary{}, err
		}
		if !found {
			return sessiondata.CompactionSummary{}, fmt.Errorf("%w: compaction %s", sessiondata.ErrCompactionSummaryUnavailable, compactionID)
		}
		record, ok := matchCompactionSummary(records, entry)
		if !ok {
			return sessiondata.CompactionSummary{}, fmt.Errorf("%w: compaction %s", sessiondata.ErrCompactionSummaryUnavailable, compactionID)
		}
		return compactionSummaryFrom(record)
	}
	return sessiondata.CompactionSummary{}, fmt.Errorf("%w: %s", sessiondata.ErrCompactionSummaryUnavailable, sessionID)
}

// compactionSummaryFrom answers one rollout record's text, refusing a fold
// that recorded no summary rather than presenting an empty one.
func compactionSummaryFrom(record codexsessions.CompactionSummaryRecord) (sessiondata.CompactionSummary, error) {
	text := strings.TrimSpace(record.Message)
	if text == "" {
		return sessiondata.CompactionSummary{}, sessiondata.ErrCompactionSummaryUnavailable
	}
	return sessiondata.CompactionSummary{Text: text}, nil
}

// findContextCompactionItem searches the thread's persisted items for the
// contextCompaction item with itemID and answers its timestamps.
func (a *Adapter) findContextCompactionItem(ctx context.Context, sessionID, itemID string) (appserver.ItemEntry, bool, error) {
	if strings.TrimSpace(a.src.Home) == "" {
		return appserver.ItemEntry{}, false, fmt.Errorf("codex home is not configured")
	}
	callCtx, cancel := context.WithTimeout(ctx, transcriptRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, a.src.Home)
	if err != nil {
		return appserver.ItemEntry{}, false, err
	}
	defer client.Close()
	thread, err := client.ReadThread(callCtx, sessionID)
	if err != nil {
		return appserver.ItemEntry{}, false, err
	}
	if codexHistoryIsLegacy(thread.HistoryMode) {
		return appserver.ItemEntry{}, false, nil
	}
	cursor := ""
	for page := 0; page < compactionItemScanPages; page++ {
		items, err := client.ThreadItemsList(callCtx, sessionID, appserver.ThreadItemsParams{
			Cursor: cursor, Limit: compactionItemPageLimit, SortDirection: "desc", DeferImages: true,
		})
		if err != nil {
			return appserver.ItemEntry{}, false, err
		}
		for _, entry := range items.Data {
			var item struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			}
			if json.Unmarshal(entry.Item, &item) != nil {
				continue
			}
			if item.Type == "contextCompaction" && strings.TrimSpace(item.ID) == itemID {
				return entry, true, nil
			}
		}
		cursor = strings.TrimSpace(items.NextCursor)
		if cursor == "" {
			break
		}
	}
	return appserver.ItemEntry{}, false, nil
}

// matchCompactionSummary picks the rollout fold nearest the item's own time.
//
// The item store and the rollout live in two stores and name the fold in two
// ways, so time is the shared fact: a contextCompaction item completes when
// the rollout writes its compacted row. An item with no timestamps falls back
// to the newest recorded fold.
func matchCompactionSummary(records []codexsessions.CompactionSummaryRecord, entry appserver.ItemEntry) (codexsessions.CompactionSummaryRecord, bool) {
	if len(records) == 0 {
		return codexsessions.CompactionSummaryRecord{}, false
	}
	target := int64(0)
	if entry.CompletedAtMs != nil {
		target = *entry.CompletedAtMs
	} else if entry.StartedAtMs != nil {
		target = *entry.StartedAtMs
	}
	if target == 0 {
		return records[len(records)-1], true
	}
	best := records[0]
	bestDiff := absMillis(best.TimestampMs - target)
	for _, record := range records[1:] {
		diff := absMillis(record.TimestampMs - target)
		if diff <= bestDiff {
			best, bestDiff = record, diff
		}
	}
	return best, true
}

func absMillis(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
