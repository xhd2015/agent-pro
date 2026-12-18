package folds

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
)

// UserRowID is the consumer that remembers where every user message sits in
// the log: its seq and its length, never its text.
//
// It exists because "how many messages has the verifier not been given yet?"
// used to be answered by projecting the whole session -- which is the same
// mistake, at a smaller scale, that made a 105% CPU: a question about two
// integers should not cost a decode of every row ever written. This fold pays
// for each row exactly once and then stops, because the answer is a range over
// seqs.
//
// The text is deliberately not kept. The verifier's prompt quotes the messages
// itself, from seq; keeping a copy here would double the disk cache and give a
// second place for the two to disagree.
const UserRowID = "dsh/user-rows"

// dshUserRowCap bounds the fold. A session with more unread user messages than
// this cannot ask for all of them in one prompt anyway -- the prompt keeps the
// last verificationRowCap -- so a fold that remembers more would only make the
// cache file bigger than the answer it feeds.
const dshUserRowCap = 64

// dshUserRowBytes bounds the text the fold keeps. The cap above bounds the row
// count; this bounds the weight, because twenty messages that each quote a
// stack trace are a different file from twenty one-liners.
const dshUserRowBytes = 256 << 10

// dshUserRow is one user message. The text is kept: the prompt quotes the
// reader's own words, and re-reading the log to fetch them is exactly the cost
// this fold exists to avoid.
type dshUserRow struct {
	Seq  int64  `json:"seq"`
	Text string `json:"text"`
	Time int64  `json:"time,omitempty"`
	// RequestID is the caller-minted prompt identity the row was accepted under
	// (`source.rpcId`), when it carried one.
	RequestID string `json:"requestId,omitempty"`
	// Reply is how the agent closed this turn: the last assistant message with
	// text before the next user row.
	//
	// It rides here because this fold is the only place that sees both sides in
	// order. The prompt tells the verifier to read the agent's closing message to
	// learn which of two jobs the round was, and when the prompt's rows were fed
	// from user rows alone that sentence had nowhere to come from.
	Reply *dshAgentReply `json:"reply,omitempty"`
}

// dshAgentReply is one agent sentence, with the instant it was written so the
// prompt can stamp it the way it stamps the user's own lines.
type dshAgentReply struct {
	Seq  int64  `json:"seq,omitempty"`
	Text string `json:"text"`
	Time int64  `json:"time,omitempty"`
}

// dshUserRowState is the tail of user messages, oldest first.
type dshUserRowState struct {
	Rows []dshUserRow `json:"rows,omitempty"`
	// Last is the newest user seq seen, even when it was trimmed out of Rows.
	// It is the cheap answer to "has anything been said since the offset".
	Last int64 `json:"last,omitempty"`
	// Total counts user rows over the session's life.
	Total int64 `json:"total,omitempty"`
	// Reply is the newest turn's closing agent sentence. It has no user row to
	// hang on yet: the row it belongs to is the last one, and the next user
	// message is what closes that turn.
	Reply *dshAgentReply `json:"reply,omitempty"`
}

// UserRow folds user-message positions.
//
// A `user/message` carries a source kind. Only the reader's own rows count: a
// goal continuation and a scheduled trigger are the system speaking, and a
// verifier's report arrives as an ordinary user row, which is the point -- the
// verifier has to read what the reader said and what it itself reported, so both
// are rows the offset advances over.
func UserRow() consumers.Consumer {
	return &consumers.Typed[dshUserRowState]{
		Name: UserRowID,
		// Ver 2 carries the agent's closing sentence and drops the machine rows
		// that used to be counted as the reader speaking.
		//
		// Ver 3 fixes where that sentence is read from: v2 looked for its blocks
		// at `data.content`, but an assistant row nests them under `data.message`,
		// so every cached v2 row was stored with no reply. Without this bump a
		// machine that already ran v2 keeps its empty replies and the prompt stays
		// as bare as before.
		//
		// Ver 4 keeps an image-only reader message as a placeholder. A cached v3
		// fold dropped those rows entirely, so without the bump the count and the
		// prompt stay silent about screenshots a reader sent before the upgrade.
		// Ver 5 keeps the prompt identity a user row was accepted under.
		Ver:   5,
		Watch: []string{"user/message", "assistant/message"},
		Apply: foldDshUserRow,
	}
}

func foldDshUserRow(state *dshUserRowState, ev consumers.Event, _ consumers.Point) error {
	type block struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	var payload struct {
		Source struct {
			Kind  string `json:"kind"`
			RPCID string `json:"rpcId"`
		} `json:"source"`
		// A reader's own row keeps its blocks here.
		Content []block `json:"content"`
		// An assistant row nests them one level down, under `message`. Reading
		// only `content` left every agent row empty -- 24k of them in one real
		// session -- so the fold had nothing to quote and the prompt kept showing
		// the user's ask with no answer under it.
		Message struct {
			Content []block `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(ev.Data, &payload) != nil {
		return nil
	}
	blocks := payload.Content
	if len(blocks) == 0 {
		blocks = payload.Message.Content
	}
	// A wrapper with no text is not a message: the image rows, the empty harness
	// envelopes, and a step that only called tools would inflate the number past
	// what a reader can point at. Reasoning blocks are the agent thinking, not a
	// sentence it said, so only `text` counts.
	//
	// Images are the exception, and only for the reader: a screenshot with no
	// words is still what the reader asked about. Dropping it made the pending
	// count skip that request and the prompt silent about it, so the verifier
	// judged the words alone. The prompt is text, so the row says what it was.
	text := ""
	images := 0
	for _, b := range blocks {
		if b.Type == "image" {
			images++
			continue
		}
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			text += b.Text
		}
	}
	if strings.TrimSpace(text) == "" && ev.Type == "user/message" && images > 0 {
		text = readerImagePlaceholder(images)
	}
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if ev.Type == "assistant/message" {
		// Held, not attached: the turn it concludes is still open, and only the
		// next user message can close it. Keeping every assistant row would make
		// this fold a transcript copy; keeping the last one is what the prompt
		// quotes.
		state.Reply = &dshAgentReply{Seq: ev.Seq, Text: text, Time: ev.Time}
		return nil
	}
	if ev.Type != "user/message" {
		return nil
	}
	// A `user/message` carries a source kind, and only `user` is the reader
	// speaking. DSH writes its own context through the same row type: the time
	// sample before a turn, a goal continuation, a plugin notice. Counting those
	// made the verifier read "User: Time sampled while preparing turn 10, step 1"
	// as something the reader had asked for.
	//
	// An empty kind is a record from before the field existed, and is kept for
	// the same reason `Enabled` reads absent as enabled: an upgrade must not
	// discard history.
	if kind := strings.TrimSpace(payload.Source.Kind); kind != "" && kind != "user" {
		return nil
	}
	// This user message opens a new turn, so the reply being held belongs to the
	// row it followed.
	if n := len(state.Rows); n > 0 && state.Reply != nil {
		state.Rows[n-1].Reply = state.Reply
	}
	state.Reply = nil
	state.Total++
	state.Last = ev.Seq
	state.Rows = append(state.Rows, dshUserRow{Seq: ev.Seq, Text: text, Time: ev.Time, RequestID: strings.TrimSpace(payload.Source.RPCID)})
	if len(state.Rows) > dshUserRowCap {
		state.Rows = state.Rows[len(state.Rows)-dshUserRowCap:]
	}
	for len(state.Rows) > 1 && rowsBytes(state.Rows) > dshUserRowBytes {
		state.Rows = state.Rows[1:]
	}
	return nil
}

// rowsBytes measures what a row actually costs on disk, which includes the
// agent's closing sentence it carries. Counting only the user text left the
// 256 KB budget blind to the half that grows fastest: a reply can be many times
// longer than the question it answers -- one real session had a 5 KB reply to a
// 40 character ask -- so a full fold could sit well over the cap this constant
// promises without anything trimming it.
func rowsBytes(rows []dshUserRow) int {
	total := 0
	for _, row := range rows {
		total += len(row.Text)
		if row.Reply != nil {
			total += len(row.Reply.Text)
		}
	}
	return total
}

// readerImagePlaceholder stands in for a message the reader sent as images only.
//
// The prompt quotes text, so an image-only row needs a line; a blank one would
// be dropped again by every later reader of the queue. The count matches what
// the reader did, and "image" is the one word both ends can agree on.
func readerImagePlaceholder(images int) string {
	if images == 1 {
		return "[image]"
	}
	return fmt.Sprintf("[%d images]", images)
}

// unreadRows reports the user rows after fromSeq, oldest first.
