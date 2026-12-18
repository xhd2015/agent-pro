// Package conformance is the paging contract as an executable test.
//
// An adapter "implementing Transcript" is not the same thing as an adapter
// honouring the contract: three of them did, and they disagreed about what the
// "more" flag meant, which direction the cursors faced, and whether an empty
// page could claim there was another. A consumer cannot tell those apart from
// the interface, so the interface alone never caught it.
//
// This kit is that missing test. An adapter's own suite calls Conformance with
// the adapter and a session it seeded; the kit drives the adapter the way a
// reader does -- page back to the head, page forward to the tail, hand each
// answer's cursor back -- and asserts the answers join up.
//
// Each property is a Check that answers an error instead of failing a test, so
// the kit can also be pointed at a deliberately broken adapter (see
// conformance_test.go) and show that it catches what it claims to catch. A kit
// nobody has watched fail is a kit that passes everything.
package conformance

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Options describe the adapter under test and the session to drive it with.
type Options struct {
	// Adapter is the adapter under test.
	Adapter sessionadapter.Adapter
	// Session seeds one session in the adapter's own storage and answers its
	// id. Every page is read from that one session: a cursor means nothing
	// against a fresh fixture.
	Session func(t *testing.T) string
	// Rows is how many transcript rows Session's session holds.
	Rows int
	// Limit is the page size the kit asks for. Zero asks for 2, which makes
	// every multi-page property visible on a fixture of a few rows.
	Limit int
	// Append adds one row to the session. Only the incremental properties need
	// it; an adapter that implements no TranscriptFollower leaves it nil.
	Append func(t *testing.T, sessionID string)
}

// Options.limit is the page size every property shares: two pages of a
// three-row session are enough to see the seams, and small enough that a
// fixture does not have to be large to exercise them.
func (o Options) limit() int {
	if o.Limit > 0 {
		return o.Limit
	}
	if o.Rows > 2 {
		return 2
	}
	return 1
}

// ErrNotImplemented reports an adapter that honestly lacks the capability a
// check exercises. It is not a violation: a runner with no way to learn that
// something was appended implements no follower, and that is the answer the
// capability system is designed to allow. A check that answers this is skipped
// rather than failed, and the skip is visible in the output.
var ErrNotImplemented = errors.New("not implemented by this adapter")

// Check is one property of the paging contract. Run answers a nil error when
// the adapter honours it and a description of the violation when it does not.
type Check struct {
	Name string
	Run  func(t *testing.T, opts Options) error
}

// Checks is the whole contract, in the order a reader meets it: the opening
// page names its directions; paging back reaches the head and stops; paging
// forward reaches the tail and stops; the two directions meet without a gap or
// an overlap; and an incremental read answers only what is new.
func Checks() []Check {
	return []Check{
		{"PagingNamesItsOwnDirections", pagingNamesItsOwnDirections},
		{"BackwardReachesTheHeadAndStops", backwardReachesTheHeadAndStops},
		{"ForwardReachesTheTailAndStops", forwardReachesTheTailAndStops},
		{"TheDirectionsMeet", theDirectionsMeet},
		{"APagePastTheHeadIsEmpty", aPagePastTheHeadIsEmpty},
		{"FollowerAnswersOnlyWhatIsNew", followerAnswersOnlyWhatIsNew},
	}
}

// Conformance drives one adapter through every property of the contract.
func Conformance(t *testing.T, opts Options) {
	t.Helper()
	for _, check := range Checks() {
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

// reader is the adapter under test, validated once so every property can assume
// it answers a transcript at all.
func reader(t *testing.T, opts Options) (sessionadapter.TranscriptReader, error) {
	if opts.Adapter == nil {
		return nil, fmt.Errorf("no adapter")
	}
	if opts.Session == nil {
		return nil, fmt.Errorf("no session seed")
	}
	r, ok := opts.Adapter.(sessionadapter.TranscriptReader)
	if !ok {
		return nil, fmt.Errorf("%s implements no TranscriptReader", opts.Adapter.Source().ID)
	}
	return r, nil
}

func read(t *testing.T, r sessionadapter.TranscriptReader, sessionID string, q sessiondata.Query) (sessiondata.Page, error) {
	page, err := r.Transcript(context.Background(), sessionID, q)
	if err != nil {
		return sessiondata.Page{}, fmt.Errorf("transcript(cursor=%q direction=%q): %w", q.Cursor, q.Direction.Normalize(), err)
	}
	return page, nil
}

func pagingNamesItsOwnDirections(t *testing.T, opts Options) error {
	r, err := reader(t, opts)
	if err != nil {
		return err
	}
	page, err := read(t, r, opts.Session(t), sessiondata.Query{Direction: sessiondata.Backward, Limit: opts.limit()})
	if err != nil {
		return err
	}
	if len(page.Rows) == 0 {
		return fmt.Errorf("the opening read answered no rows for a %d-row session", opts.Rows)
	}
	for _, c := range []struct {
		name  string
		has   bool
		which sessiondata.Cursor
	}{
		{"older", page.Paging.HasOlder, page.Paging.Older},
		{"newer", page.Paging.HasNewer, page.Paging.Newer},
	} {
		if c.has && c.which == "" {
			return fmt.Errorf("reported a %s page with no cursor to read it from: %+v", c.name, page.Paging)
		}
	}
	if page.Paging.Older == "" {
		return fmt.Errorf("the tail page named no older cursor, so a reader cannot page back at all")
	}
	if page.Paging.HasNewer {
		return fmt.Errorf("the opening read is the newest page, but it reported a newer one: %+v", page.Paging)
	}
	return nil
}

func backwardReachesTheHeadAndStops(t *testing.T, opts Options) error {
	r, err := reader(t, opts)
	if err != nil {
		return err
	}
	sessionID := opts.Session(t)
	seen := map[sessiondata.RowID]bool{}
	cursor := sessiondata.Cursor("")
	for steps := 0; ; steps++ {
		if steps > opts.Rows+2 {
			return fmt.Errorf("paging backward never reached the head after %d pages", steps)
		}
		page, err := read(t, r, sessionID, sessiondata.Query{Cursor: cursor, Direction: sessiondata.Backward, Limit: opts.limit()})
		if err != nil {
			return err
		}
		for _, row := range page.Rows {
			if seen[row.ID] {
				return fmt.Errorf("row %q came back on a second page: the pages overlap", row.ID)
			}
			seen[row.ID] = true
		}
		if !page.Paging.HasOlder {
			// The head. The page still names its first row, which is fine; what
			// must not happen is an older page a reader can tap into and get
			// nothing back.
			break
		}
		if page.Paging.Older == "" {
			return fmt.Errorf("reported an older page with no cursor: the reader is stuck")
		}
		cursor = page.Paging.Older
	}
	if len(seen) != opts.Rows {
		return fmt.Errorf("paging to the head yielded %d rows, want %d: a row was lost", len(seen), opts.Rows)
	}
	return nil
}

func forwardReachesTheTailAndStops(t *testing.T, opts Options) error {
	r, err := reader(t, opts)
	if err != nil {
		return err
	}
	sessionID := opts.Session(t)
	opening, err := read(t, r, sessionID, sessiondata.Query{Direction: sessiondata.Backward, Limit: opts.limit()})
	if err != nil {
		return err
	}
	if opening.Paging.HasNewer {
		return fmt.Errorf("the opening read is the newest page but reported a newer one")
	}
	seen := map[sessiondata.RowID]bool{}
	cursor := sessiondata.Cursor("")
	for steps := 0; ; steps++ {
		if steps > opts.Rows+2 {
			return fmt.Errorf("paging forward never reached the tail after %d pages", steps)
		}
		page, err := read(t, r, sessionID, sessiondata.Query{Cursor: cursor, Direction: sessiondata.Forward, Limit: opts.limit()})
		if err != nil {
			return err
		}
		for _, row := range page.Rows {
			if seen[row.ID] {
				return fmt.Errorf("row %q came back twice reading forward: the pages overlap", row.ID)
			}
			seen[row.ID] = true
		}
		if !page.Paging.HasNewer {
			break
		}
		if page.Paging.Newer == "" {
			return fmt.Errorf("reported a newer page with no cursor: the reader is stuck")
		}
		cursor = page.Paging.Newer
	}
	if len(seen) != opts.Rows {
		return fmt.Errorf("paging forward yielded %d rows, want %d: a row was lost", len(seen), opts.Rows)
	}
	return nil
}

// theDirectionsMeet is the seam between paging and incremental reads: the Newer
// a backward page answers is the cursor a forward read continues from, and the
// Older a forward page answers is the cursor a backward read continues from. If
// the two disagree a reader that pages and then follows repeats or skips a row,
// which is the class of bug this whole type exists to remove.
func theDirectionsMeet(t *testing.T, opts Options) error {
	r, err := reader(t, opts)
	if err != nil {
		return err
	}
	sessionID := opts.Session(t)
	tail, err := read(t, r, sessionID, sessiondata.Query{Direction: sessiondata.Backward, Limit: opts.limit()})
	if err != nil {
		return err
	}
	if tail.Paging.Newer == "" {
		return fmt.Errorf("the tail page named no newer cursor")
	}
	forward, err := read(t, r, sessionID, sessiondata.Query{Cursor: tail.Paging.Newer, Direction: sessiondata.Forward, Limit: opts.limit()})
	if err != nil {
		return err
	}
	last := tail.Rows[len(tail.Rows)-1]
	for _, row := range forward.Rows {
		if row.ID == last.ID {
			return fmt.Errorf("a forward read from the page's own newer cursor returned its last row (%q) again", last.ID)
		}
	}
	if len(forward.Rows) == 0 && forward.Paging.HasNewer {
		return fmt.Errorf("an empty forward page reported a newer page")
	}
	return nil
}

// aPagePastTheHeadIsEmpty is the invariant the original bug broke: a read that
// has nothing to answer must say so. It is asked separately from the backward
// walk because a correct adapter stops before this read -- the walk sees
// HasOlder=false at the head and never asks past it -- so only an explicit
// request past the head exercises the empty page a stale cursor produces.
func aPagePastTheHeadIsEmpty(t *testing.T, opts Options) error {
	r, err := reader(t, opts)
	if err != nil {
		return err
	}
	sessionID := opts.Session(t)
	head, err := read(t, r, sessionID, sessiondata.Query{Direction: sessiondata.Backward, Limit: opts.Rows + 1})
	if err != nil {
		return err
	}
	if len(head.Rows) == 0 {
		return fmt.Errorf("reading the whole session answered no rows")
	}
	past, err := read(t, r, sessionID, sessiondata.Query{Cursor: head.Paging.Older, Direction: sessiondata.Backward, Limit: opts.limit()})
	if err != nil {
		return err
	}
	if len(past.Rows) == 0 && !past.Paging.Empty() {
		return fmt.Errorf("an empty page still reported a page left to read: %+v", past.Paging)
	}
	// Truncated describes this server's read, never the conversation, so it must
	// not be what makes a page look continuable.
	if len(past.Rows) == 0 && past.Truncated && past.Paging.HasOlder {
		return fmt.Errorf("a truncated empty read reported an older page it cannot address")
	}
	return nil
}

func followerAnswersOnlyWhatIsNew(t *testing.T, opts Options) error {
	r, err := reader(t, opts)
	if err != nil {
		return err
	}
	follower, ok := opts.Adapter.(sessionadapter.TranscriptFollower)
	if !ok {
		// Honest absence: a runner with no way to know something was appended
		// implements no follower, and a caller falls back to a revision check.
		return fmt.Errorf("%s: %w", opts.Adapter.Source().ID, ErrNotImplemented)
	}
	if opts.Append == nil {
		return fmt.Errorf("%s implements TranscriptFollower but the kit cannot append a row", opts.Adapter.Source().ID)
	}
	sessionID := opts.Session(t)
	whole, err := read(t, r, sessionID, sessiondata.Query{Direction: sessiondata.Backward, Limit: opts.Rows + 1})
	if err != nil {
		return err
	}
	if whole.Paging.HasNewer {
		return fmt.Errorf("reading the whole session still reported a newer page")
	}
	from := whole.Paging.Newer
	current, err := follower.Delta(context.Background(), sessionID, from, opts.limit(), true)
	if err != nil {
		return fmt.Errorf("delta on a current session: %w", err)
	}
	if len(current.Rows) != 0 {
		return fmt.Errorf("delta before an append returned %d rows", len(current.Rows))
	}
	if current.From != from {
		return fmt.Errorf("delta echoed from=%q, want the cursor it was asked with (%q)", current.From, from)
	}
	opts.Append(t, sessionID)
	delta, err := follower.Delta(context.Background(), sessionID, from, opts.limit(), true)
	if err != nil {
		return fmt.Errorf("delta after an append: %w", err)
	}
	if len(delta.Rows) == 0 {
		return fmt.Errorf("delta after an append returned no rows")
	}
	return nil
}
