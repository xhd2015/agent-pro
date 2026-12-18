package conformance

import (
	"context"
	"fmt"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The kit is only worth having if it fails an implementation that breaks the
// contract. Each fake here honours the interface and gets exactly one thing
// wrong; the test below asserts the kit catches every one of them. A kit that
// passes a broken adapter is the bug this package exists to prevent.

type fakeAdapter struct {
	rows []sessiondata.Message
	// defect selects the one thing this fake gets wrong.
	defect string
}

func (f *fakeAdapter) Source() sessiondata.Source {
	return sessiondata.Source{ID: "fake", Runner: "fake"}
}
func (f *fakeAdapter) Close() error { return nil }

func (f *fakeAdapter) Activity(ctx context.Context, sessionID string) (sessiondata.Snapshot, error) {
	return sessiondata.Snapshot{}, nil
}

func (f *fakeAdapter) Transcript(ctx context.Context, sessionID string, q sessiondata.Query) (sessiondata.Page, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	rows := append([]sessiondata.Message(nil), f.rows...)
	dir := q.Direction.Normalize()

	start, end := 0, len(rows)
	if dir == sessiondata.Backward {
		if c := string(q.Cursor); c != "" {
			var seq int64
			if _, err := fmt.Sscanf(c, "%d", &seq); err != nil {
				return sessiondata.Page{}, err
			}
			end = 0
			for i, r := range rows {
				if r.Seq < seq {
					end = i + 1
				}
			}
		}
		start = end - limit
		if start < 0 {
			start = 0
		}
	} else {
		if c := string(q.Cursor); c != "" {
			var seq int64
			if _, err := fmt.Sscanf(c, "%d", &seq); err != nil {
				return sessiondata.Page{}, err
			}
			for i, r := range rows {
				if r.Seq > seq {
					start = i
					break
				}
			}
		}
		end = start + limit
		if end > len(rows) {
			end = len(rows)
		}
	}

	page := sessiondata.Page{Rows: rows[start:end]}
	// A page with no rows names no boundary row, so it has no cursor and no
	// direction to continue in: there is nothing here to continue from.
	if len(page.Rows) > 0 {
		page.Paging.Older = cursorOf(page.Rows[0])
		page.Paging.Newer = cursorOf(page.Rows[len(page.Rows)-1])
		page.Paging.HasOlder = start > 0
		page.Paging.HasNewer = end < len(rows)
	}

	switch f.defect {
	case "emptyPageClaimsMore":
		// The original bug: an empty read still reports an older page.
		if len(page.Rows) == 0 {
			page.Paging.HasOlder = true
		}
	case "cursorsFlipped":
		page.Paging.Older, page.Paging.Newer = page.Paging.Newer, page.Paging.Older
	case "headNeverStops":
		page.Paging.HasOlder = true
	case "truncatedAndStillOffering":
		// A read that was cut short must not offer a page it cannot address.
		page.Truncated = true
		page.Paging.HasOlder = true
	case "forwardRepeatsBoundary":
		// The boundary row is answered again by the next page.
		if dir == sessiondata.Forward && q.Cursor != "" && len(page.Rows) > 0 && start > 0 {
			page.Rows = append([]sessiondata.Message{rows[start-1]}, page.Rows...)
		}
	case "cursorlessOlderPage":
		if page.Paging.HasOlder {
			page.Paging.Older = ""
		}
	}
	return page, nil
}

func (f *fakeAdapter) Await(ctx context.Context, sessionID string, from sessiondata.Cursor) error {
	return nil
}

func (f *fakeAdapter) Delta(ctx context.Context, sessionID string, from sessiondata.Cursor, limit int, includeTools bool) (sessiondata.Delta, error) {
	after := int64(-1)
	if from != "" {
		var seq int64
		if _, err := fmt.Sscanf(string(from), "%d", &seq); err != nil {
			return sessiondata.Delta{}, err
		}
		after = seq
	}
	out := sessiondata.Delta{From: from}
	for _, row := range f.rows {
		if row.Seq > after {
			out.Rows = append(out.Rows, row)
		}
	}
	if f.defect == "staleDelta" && len(f.rows) > 0 {
		last := f.rows[len(f.rows)-1]
		out.Rows = append(out.Rows, last)
	}
	if f.defect == "deltaIgnoresCursor" {
		out.Rows = append([]sessiondata.Message(nil), f.rows...)
	}
	if len(out.Rows) > 0 {
		out.Paging.Older = cursorOf(out.Rows[0])
		out.Paging.Newer = cursorOf(out.Rows[len(out.Rows)-1])
	}
	return out, nil
}

func (f *fakeAdapter) seed(t *testing.T) string { return "fake-session" }

func (f *fakeAdapter) appendRow(t *testing.T, sessionID string) {
	next := int64(len(f.rows) + 1)
	f.rows = append(f.rows, sessiondata.Message{
		Seq: next, Time: next * 10, Kind: "user",
		ID: sessiondata.RowID(fmt.Sprintf("%d", next)),
	})
}

func fixture(defect string) *fakeAdapter {
	f := &fakeAdapter{defect: defect}
	for i := 1; i <= 5; i++ {
		kind := "assistant"
		if i == 1 || i == 4 {
			kind = "user"
		}
		f.rows = append(f.rows, sessiondata.Message{
			Seq: int64(i), Time: int64(i) * 10, Kind: kind,
			ID: sessiondata.RowID(fmt.Sprintf("%d", i)),
		})
	}
	return f
}

func cursorOf(row sessiondata.Message) sessiondata.Cursor {
	return sessiondata.Cursor(fmt.Sprintf("%d", row.Seq))
}

func optsFor(f *fakeAdapter) Options {
	return Options{Adapter: f, Session: f.seed, Rows: len(f.rows), Limit: 2, Append: f.appendRow}
}

// failures runs every check and answers the ones that reported a violation.
func failures(t *testing.T, opts Options) map[string]error {
	t.Helper()
	out := map[string]error{}
	for _, check := range Checks() {
		if err := check.Run(t, opts); err != nil {
			out[check.Name] = err
		}
	}
	return out
}

// A correct adapter passes every check: the kit does not fail good code.
func TestConformancePassesACorrectAdapter(t *testing.T) {
	if got := failures(t, optsFor(fixture(""))); len(got) != 0 {
		t.Fatalf("the kit failed a correct adapter: %v", got)
	}
}

// Every defect is caught by at least one check: the kit is not blind.
func TestConformanceCatchesEveryDefect(t *testing.T) {
	for _, defect := range []string{
		"emptyPageClaimsMore",
		"cursorsFlipped",
		"headNeverStops",
		"truncatedAndStillOffering",
		"forwardRepeatsBoundary",
		"cursorlessOlderPage",
		"deltaIgnoresCursor",
	} {
		t.Run(defect, func(t *testing.T) {
			got := failures(t, optsFor(fixture(defect)))
			if len(got) == 0 {
				t.Fatalf("the kit passed an adapter whose defect was %q", defect)
			}
			names := make([]string, 0, len(got))
			for name := range got {
				names = append(names, name)
			}
			t.Logf("caught by %v", names)
		})
	}
}

// Every check catches at least one defect: no check in the kit is vacuous. A
// property nobody has watched fail is a property that asserts nothing, which is
// how "all adapters implement Transcript" coexisted with three different
// meanings of its answer.
func TestEveryCheckCatchesSomething(t *testing.T) {
	defects := []string{
		"emptyPageClaimsMore", "cursorsFlipped", "headNeverStops",
		"truncatedAndStillOffering", "forwardRepeatsBoundary",
		"cursorlessOlderPage", "deltaIgnoresCursor",
	}
	caught := map[string]int{}
	for _, defect := range defects {
		for name := range failures(t, optsFor(fixture(defect))) {
			caught[name]++
		}
	}
	for _, check := range Checks() {
		if caught[check.Name] == 0 {
			t.Fatalf("check %q passed every broken adapter: it asserts nothing", check.Name)
		}
	}
}

var _ sessionadapter.Adapter = (*fakeAdapter)(nil)
