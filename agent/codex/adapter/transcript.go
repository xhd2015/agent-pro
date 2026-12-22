package adapter

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// transcriptRPCTimeout bounds one app-server round trip of a transcript read.
// A daemon that cannot answer inside it is treated as absent: the caller falls
// back to the rollout it can always read.
const transcriptRPCTimeout = 5 * time.Second

// transcriptDefaultLimit is the page a caller gets when it names no limit.
const transcriptDefaultLimit = 50

// Transcript answers one bounded transcript window for a Codex session.
//
// The app-server's persisted history is read first: it is the same item store
// Codex's own TUI pages through (thread/items/list), it already resolves the
// rollout's duplicated copies into one row per item, and its item ids are the
// identity a detail read takes. A session that Codex still keeps as a legacy
// rollout (`historyMode: legacy`), or a home with no daemon, is read from the
// rollout through the same neutral DTOs.
func (a *Adapter) Transcript(ctx context.Context, sessionID string, q sessiondata.Query) (sessiondata.Page, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Page{}, err
	}
	// A page is also the record of which reader answered: the cursors it carries
	// are that reader's tokens, and the next read -- paged or incremental -- has
	// to arrive at the same one. Recording it here means the answer and the fact
	// can never disagree, because they are written together.
	state := a.follow(sessionID)
	page, err := a.transcript(ctx, sessionID, q, state)
	if err != nil {
		return sessiondata.Page{}, err
	}
	if state.path != followPathUnknown {
		state.remember(page.Window)
	}
	page = a.applyManualCompactionRows(sessionID, page)
	return a.applyBoundRoute(sessionID, page), nil
}

// applyBoundRoute makes the page report the route the session is bound to: a
// model pick that recorded a process-scoped connection (one the next launch
// compiles into flags) is what the reader should see, not the thread's old
// provider/model, which the pick never rewrites.
func (a *Adapter) applyBoundRoute(sessionID string, page sessiondata.Page) sessiondata.Page {
	conn, err := codexsessions.BoundCodexConnection(a.src.Home, sessionID)
	if err != nil || conn == nil {
		return page
	}
	page.Provider = strings.TrimSpace(conn.Provider)
	page.Model = strings.TrimSpace(conn.Model)
	page.ReasoningEffort = strings.TrimSpace(conn.Reasoning.Effort)
	return page
}

// transcript dispatches one read and records which reader answered it.
//
// The dispatch is the reader's own decision -- a daemon that is absent or a
// thread that turned legacy moves the session to the rollout -- so the path is
// written where the decision is made, not guessed from the cursor afterwards.
func (a *Adapter) transcript(ctx context.Context, sessionID string, q sessiondata.Query, state *followState) (sessiondata.Page, error) {
	if page, ok := a.appServerTranscript(ctx, sessionID, q); ok {
		state.path = followPathAppServer
		return page, nil
	}
	state.path = followPathRollout
	return a.rolloutTranscript(ctx, sessionID, q)
}

// TranscriptRevision answers the identity a warm window is checked against:
// the revision of the thread's persisted items when the app-server has one.
func (a *Adapter) TranscriptRevision(sessionID string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), transcriptRPCTimeout)
	defer cancel()
	if rev, ok := a.appServerRevision(ctx, sessionID); ok {
		return rev, nil
	}
	return "", fmt.Errorf("transcript revision unavailable for %s", sessionID)
}

func (a *Adapter) appServerRevision(ctx context.Context, sessionID string) (string, bool) {
	if strings.TrimSpace(a.src.Home) == "" {
		return "", false
	}
	client, err := appserver.Dial(ctx, a.src.Home)
	if err != nil {
		return "", false
	}
	defer client.Close()
	thread, err := client.ReadThread(ctx, sessionID)
	if err != nil || codexHistoryIsLegacy(thread.HistoryMode) {
		return "", false
	}
	// A one-item page carries the same revision every page of this thread does.
	page, err := client.ThreadTurnsList(ctx, sessionID, appserver.ThreadItemsParams{Limit: 1, SortDirection: "desc"}, "notLoaded")
	if err != nil || page.ItemsRevision == "" {
		return "", false
	}
	return page.ItemsRevision, true
}

func codexHistoryIsLegacy(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "legacy":
		// An unset history mode is the legacy contract: the paginated methods
		// exist only for a thread the store has materialised.
		return true
	}
	return false
}

// appServerTranscript answers the window from the app-server's item history.
// ok is false whenever the runner cannot answer this window that way -- no
// socket, a legacy thread, a method-level refusal -- so the caller reads the
// rollout instead of failing.
func (a *Adapter) appServerTranscript(ctx context.Context, sessionID string, q sessiondata.Query) (sessiondata.Page, bool) {
	if strings.TrimSpace(a.src.Home) == "" {
		return sessiondata.Page{}, false
	}
	callCtx, cancel := context.WithTimeout(ctx, transcriptRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, a.src.Home)
	if err != nil {
		return sessiondata.Page{}, false
	}
	defer client.Close()
	thread, err := client.ReadThread(callCtx, sessionID)
	if err != nil || codexHistoryIsLegacy(thread.HistoryMode) {
		return sessiondata.Page{}, false
	}

	limit := q.Limit
	if limit <= 0 {
		limit = transcriptDefaultLimit
	}
	direction := q.Direction.Normalize()
	// An app-server cursor is a token this server issued, and a rollout cursor is
	// a sequence the file reader understands. They are different address spaces:
	// a bare number arriving here did not come from this reader, and passing it
	// on answers a window nobody asked for -- or, worse, an error the caller
	// reads as "this thread has no history". Refusing it lets the rollout reader
	// answer the page instead, which is where that cursor came from.
	if cursor := strings.TrimSpace(string(q.Cursor)); cursor != "" && isSequenceCursor(cursor) {
		return sessiondata.Page{}, false
	}
	// Images are deferred: a page replaces each picture with a reference, and
	// the bytes are read one at a time through Image. Without this a page of a
	// thread with screenshots is a page of base64.
	params := appserver.ThreadItemsParams{Cursor: string(q.Cursor), TurnID: q.Turn, Limit: limit, DeferImages: true}
	if direction == sessiondata.Forward {
		params.SortDirection = "asc"
	} else {
		params.SortDirection = "desc"
	}
	items, err := client.ThreadItemsList(callCtx, sessionID, params)
	if err != nil {
		// A thread that has written no rollout yet -- the one the service holds and
		// Codex's own catalogue has not seen -- has no items to page and no file to
		// fall back to. The thread the daemon just described is the whole answer:
		// an empty page that still names its workspace, its route and its title.
		// "No content yet" is never "not found".
		if _, findErr := codexsessions.Find(a.src.Home, sessionID); findErr != nil {
			return emptyThreadPage(a.src.Home, sessionID, thread), true
		}
		return sessiondata.Page{}, false
	}

	entries := make([]codexsessions.ThreadItemRow, 0, len(items.Data))
	for _, entry := range items.Data {
		row := codexsessions.ThreadItemRow{TurnID: entry.TurnID, Item: entry.Item}
		if entry.StartedAtMs != nil {
			row.StartedAtMs = *entry.StartedAtMs
		}
		if entry.CompletedAtMs != nil {
			row.CompletedAtMs = *entry.CompletedAtMs
		}
		entries = append(entries, row)
	}
	// A desc page is newest first; the pane reads a conversation oldest first.
	if direction == sessiondata.Backward {
		reverseEntries(entries)
	}
	rows := codexsessions.MapThreadItems(entries, 0)
	// The item store has no sequence number: a row's own start time is what
	// orders it in the thread, and it is stable across pages and reads. Seq is
	// the display order, not an identity -- the item id is that.
	for i := range rows {
		if rows[i].Time > 0 {
			rows[i].Seq = rows[i].Time
		}
	}

	page := sessiondata.Page{
		Provider:        thread.ModelProvider,
		Model:           thread.Model,
		ReasoningEffort: thread.ReasoningEffort,
		Title:           codexThreadTitle(a.src.Home, sessionID, thread.Name),
		Cwd:             thread.Cwd,
		UpdatedAt:       thread.UpdatedAt * 1000,
		Rows:            rows,
	}
	if !q.IncludeTools {
		page.Rows = dropToolRows(page.Rows)
	}
	// Cursors: the app server issues one for "the next page in the direction
	// just read" and one for "the page before it, the other way". The neutral
	// page names them by the direction they lead in.
	if len(page.Rows) > 0 {
		if direction == sessiondata.Forward {
			page.Window.Newer = sessiondata.Cursor(items.NextCursor)
			page.Window.Older = sessiondata.Cursor(items.BackwardsCursor)
			page.Window.HasNewer = items.NextCursor != ""
			page.Window.HasOlder = items.BackwardsCursor != ""
		} else {
			page.Window.Newer = sessiondata.Cursor(items.BackwardsCursor)
			page.Window.Older = sessiondata.Cursor(items.NextCursor)
			page.Window.HasOlder = items.NextCursor != ""
			page.Window.HasNewer = items.BackwardsCursor != ""
		}
	}
	// An empty description of a page whose rows are all filtered out is still a
	// page: the cursor it would continue from is what the caller keeps.
	_ = q
	return page, true
}

// emptyThreadPage is the page a thread with no history yet answers: the header
// the daemon states (its workspace, its route, its title, its last write) and no
// rows. It carries no cursor, because there is nothing to continue from -- a
// caller that reads again after the first turn reads the store that turn filled.
func emptyThreadPage(home, sessionID string, thread appserver.ThreadInfo) sessiondata.Page {
	return sessiondata.Page{
		Provider:        thread.ModelProvider,
		Model:           thread.Model,
		ReasoningEffort: thread.ReasoningEffort,
		Title:           codexThreadTitle(home, sessionID, thread.Name),
		Cwd:             thread.Cwd,
		UpdatedAt:       thread.UpdatedAt * 1000,
		Rows:            []sessiondata.Message{},
	}
}

// rolloutTranscript is the fallback: the same neutral page read from the
// session's rollout file.
func (a *Adapter) rolloutTranscript(ctx context.Context, sessionID string, q sessiondata.Query) (sessiondata.Page, error) {
	res, err := codexsessions.Messages(a.src.Home, sessionID, &codexsessions.MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		return sessiondata.Page{}, err
	}
	all := make([]sessiondata.Message, 0, len(res.Messages))
	for i, msg := range res.Messages {
		row := sessiondata.Message{
			ID:        sessiondata.RowID(fmt.Sprintf("%d", i+1)),
			Seq:       int64(i + 1),
			Time:      msg.Timestamp.UnixMilli(),
			Kind:      neutralKind(msg.Kind),
			Text:      msg.Text,
			Tool:      msg.Tool,
			Ref:       msg.Ref,
			Encrypted: msg.Encrypted,
			Turns:     msg.Turns,
			Pending:   msg.Pending,
		}
		if row.Kind == "" {
			continue
		}
		if msg.Kind == codexsessions.MessageKindCompaction && strings.TrimSpace(msg.Ref) != "" {
			row.Compaction = &sessiondata.CompactionAddress{CompactionID: sessiondata.CompactionID(strings.TrimSpace(msg.Ref))}
		}
		all = append(all, row)
	}
	page := sessiondata.Page{
		Provider: res.Provider,
		Model:    res.Model,
		Title:    codexThreadTitle(a.src.Home, sessionID, ""),
		Cwd:      res.CWD,
	}
	// The rollout reader is a whole-thread read: it has no cursor to continue
	// from, so a page is the tail a caller asked for.
	if !q.IncludeTools {
		all = dropToolRows(all)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = transcriptDefaultLimit
	}
	// A cursor this reader cannot parse is not "no cursor": the rollout addresses
	// rows by sequence, and a token from the app-server belongs to the other
	// reader. Treating it as absent answered the oldest page to a caller that
	// asked to continue — a wrong window that looks like a real one.
	if cursor := strings.TrimSpace(string(q.Cursor)); cursor != "" {
		if _, ok := cursorSeq(q.Cursor); !ok {
			return sessiondata.Page{}, fmt.Errorf("%w: rollout read asked with %q", sessionadapter.ErrForeignCursor, cursor)
		}
	}
	var hasOlder, hasNewer bool
	if direction := q.Direction.Normalize(); direction == sessiondata.Forward {
		if cursor, ok := cursorSeq(q.Cursor); ok {
			all = afterSeq(all, cursor)
		}
		hasNewer = len(all) > limit
		if len(all) > limit {
			all = all[:limit]
		}
	} else {
		if cursor, ok := cursorSeq(q.Cursor); ok {
			all = beforeSeq(all, cursor)
		}
		hasOlder = len(all) > limit
		// A backward read with no cursor is the newest page: nothing is after
		// it. With a cursor it is an interior page, and the rows a reader came
		// from are the newer ones.
		if seq, ok := cursorSeq(q.Cursor); ok && seq > 0 {
			hasNewer = true
		}
		if len(all) > limit {
			all = all[len(all)-limit:]
		}
	}
	page.Rows = all
	if len(all) > 0 {
		page.Window = sessiondata.Window{
			Older:    cursorOfSeq(all[0].Seq),
			Newer:    cursorOfSeq(all[len(all)-1].Seq),
			HasOlder: hasOlder,
			HasNewer: hasNewer,
		}
	}
	return page, nil
}

// neutralKind maps the Codex rollout reader's kinds onto the neutral words.
func neutralKind(kind string) string {
	switch kind {
	case codexsessions.MessageKindUser:
		return "user"
	case codexsessions.MessageKindResponse:
		return "assistant"
	case codexsessions.MessageKindTool:
		return "tool"
	case codexsessions.MessageKindThinking:
		return "thinking"
	case codexsessions.MessageKindCompaction:
		// A fold is a `command` row in the neutral vocabulary, which is the word the
		// DSH adapter already uses for both of its fold forms: the `/compact` a
		// reader typed and the automatic checkpoint nobody asked for. The two never
		// collide, because `Tool` carries the command name only when someone typed
		// one -- and Codex cannot run a command at all (its registry answer has
		// Command false), so every Codex fold is the automatic form.
		//
		// Spelling it `compaction` here was the reason a Codex fold had no card: the
		// word is in the neutral list, but the Messages tab renders a fold from
		// `command` and had no branch for it, so the row fell through to an assistant
		// bubble and the fold read as prose.
		return "command"
	case codexsessions.MessageKindRollback:
		return "rollback"
	}
	return kind
}

func dropToolRows(rows []sessiondata.Message) []sessiondata.Message {
	out := rows[:0]
	for _, row := range rows {
		if row.Kind == "tool" {
			continue
		}
		out = append(out, row)
	}
	return out
}

func reverseEntries(rows []codexsessions.ThreadItemRow) {
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
}

// codexThreadTitle is the name Codex keeps for the thread: the session index
// first (a rename and a generated title both write it), then the name in the
// thread response.
func codexThreadTitle(home, sessionID, threadName string) string {
	if name := strings.TrimSpace(codexsessions.ThreadNames(home)[sessionID]); name != "" {
		return name
	}
	return strings.TrimSpace(threadName)
}

// isSequenceCursor reports whether a cursor is the rollout's spelling: digits
// only, which is how a row's sequence is written. It is deliberately a shape test
// and not a parse: the question is "did the file reader issue this", and the
// app-server's tokens carry a separator that a sequence never does.
func isSequenceCursor(cursor string) bool {
	if cursor == "" {
		return false
	}
	for _, r := range cursor {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func cursorOfSeq(seq int64) sessiondata.Cursor {
	if seq <= 0 {
		return ""
	}
	return sessiondata.Cursor(fmt.Sprintf("%d", seq))
}

func cursorSeq(c sessiondata.Cursor) (int64, bool) {
	raw := strings.TrimSpace(string(c))
	if raw == "" {
		return 0, false
	}
	var seq int64
	if _, err := fmt.Sscanf(raw, "%d", &seq); err != nil || seq <= 0 {
		return 0, false
	}
	return seq, true
}

func afterSeq(rows []sessiondata.Message, seq int64) []sessiondata.Message {
	out := rows[:0]
	for _, row := range rows {
		if row.Seq > seq {
			out = append(out, row)
		}
	}
	return out
}

func beforeSeq(rows []sessiondata.Message, seq int64) []sessiondata.Message {
	out := rows[:0]
	for _, row := range rows {
		if row.Seq < seq {
			out = append(out, row)
		}
	}
	return out
}
