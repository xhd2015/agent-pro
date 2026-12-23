package consumers

import (
	"encoding/json"
	"strconv"
)

// SettleWatchID names the consumer whose state is the published watermark.
//
// Its Version must not change when the event vocabulary grows: a version bump
// makes record.ensure drop the state, and the state is the only thing that keeps
// a rebuild from republishing every ending in a log.
const SettleWatchID = "dsh.settle-watch"

// settleWatch is the fold that remembers which turn endings were published.
//
// It folds nothing, and it reads nothing: its state is a watermark the Bus writes
// after a pass advanced the record. Fold is a pure function by contract, so a
// consumer cannot publish -- and a watermark kept outside the record would be
// lost on exactly the rebuild it exists to survive.
type settleWatch struct{}

// ID names the consumer.
func (settleWatch) ID() string { return SettleWatchID }

// Version of the fold. It stays at one: the state is the guard against a
// republish, so bumping it would drop the guard and replay every ending.
func (settleWatch) Version() int { return 1 }

// Types lists nothing: this consumer never reads an event.
func (settleWatch) Types() []string { return nil }

// New returns a pointer to a zero state.
func (settleWatch) New() any { return &settleWatchState{} }

// Fold applies one event and does nothing: the watermark is written by the Bus.
func (settleWatch) Fold(any, Event, Point) error { return nil }

// settleWatchState is what survives a restart and a rebuild.
type settleWatchState struct {
	// Published is the highest turn-ending seq this process has published for
	// this artifact.
	Published int64 `json:"published,omitempty"`
	// Artifact is the stream this watermark describes. A rebuild onto a different
	// artifact is a different stream: its row 42 is not this row 42, and carrying
	// the watermark across would swallow every event of the new log.
	Artifact string `json:"artifact,omitempty"`
}

// settledWatermarkOf reads the published watermark out of a record.
func settledWatermarkOf(rec *record) (settleWatchState, bool) {
	if rec == nil {
		return settleWatchState{}, false
	}
	entry, ok := rec.Consumers[SettleWatchID]
	if !ok || len(entry.State) == 0 {
		return settleWatchState{}, false
	}
	var state settleWatchState
	if json.Unmarshal(entry.State, &state) != nil {
		return settleWatchState{}, false
	}
	return state, true
}

// storeSettledWatermark writes a watermark into a record.
func storeSettledWatermark(rec *record, state settleWatchState, seq int64) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if rec.Consumers == nil {
		rec.Consumers = map[string]consumerRecord{}
	}
	rec.Consumers[SettleWatchID] = consumerRecord{
		Version: settleWatch{}.Version(),
		Seq:     seq,
		State:   raw,
	}
	return nil
}

// carrySettleWatermark moves the published watermark from the record being
// replaced to the one replacing it.
//
// A rebuild is a new record, not a new stream: the rows are still the same log,
// and the endings already published are still spent. Dropping the watermark here
// republished every ending in the log on every rebuild -- which is the whole
// failure this state exists to prevent.
//
// A rebuild onto a different artifact is the one case the watermark does not
// carry: its seqs name rows of another log, and keeping them would swallow the
// new log's events instead.
func carrySettleWatermark(from, to *record) {
	if from == nil || to == nil {
		return
	}
	prior, ok := settledWatermarkOf(from)
	if !ok {
		return
	}
	if prior.Artifact != "" && prior.Artifact != to.ArtifactPath {
		return
	}
	if prior.Artifact == "" {
		prior.Artifact = to.ArtifactPath
	}
	_ = storeSettledWatermark(to, prior, to.LastSeq)
}

// Change is one session's fold moving past something a subscriber asked for.
//
// It names the session and the fact, not a verdict: what a closed turn means to
// a trigger is the trigger's reading, and sending a verdict would make this
// package decide for every reader.
type Change struct {
	SessionID string
	// Settled reports a turn that closed in this pass.
	Settled *TurnEnding
	// TouchMain reports writes to the session's main checkout in this pass.
	TouchMain *MainWrite
	// Advanced reports that this pass consumed new fold data for the session.
	// Unlike Settled/TouchMain it carries no interpreted fact: adapters use it
	// to re-read Activity after a tail/tool/question row moved, so a state
	// transition that is not a turn ending can still be observed.
	Advanced bool
}

// TurnEnding is one closed turn as the fold recorded it.
type TurnEnding struct {
	TurnID  string
	Outcome string
	Paused  bool
	// AtMs is the time on the row that closed the turn.
	AtMs int64
	// Seq is that row's sequence number: the identity a watermark compares.
	Seq int64
	// Turns is the outcome fold's closed-turn count after this ending. It is
	// the identity a consumer compares two sightings of one ending by -- a row
	// time moves when a later row is written, a count does not.
	Turns int64
}

// MainWrite is one turn's writes to the session's main checkout.
type MainWrite struct {
	Turn   int64
	Writes []string
	AtMs   int64
	Seq    int64
}

// Watch installs the one listener this bus notifies, and returns a stop
// function. A second call replaces the first.
//
// One listener, not one per session: a subscriber watches a directory, and the
// ids it will care about are not known when it starts. The listener runs on a
// goroutine of the bus's own -- a slow one must not stall the fold that feeds
// every reader -- and one that is not keeping up loses a change rather than
// blocking the fold. A lost change is recoverable, because the record still
// holds the state; a blocked fold is not.
func (b *Bus) Watch(fn func(Change)) func() {
	b.watchMu.Lock()
	b.watch = fn
	b.watchMu.Unlock()
	return func() {
		b.watchMu.Lock()
		if b.watch != nil {
			b.watch = nil
		}
		b.watchMu.Unlock()
	}
}

// publishSettled reports the turn ending this pass advanced past, at most once.
//
// It runs after the record is saved, so the fact that an ending was published is
// on disk before the event leaves: a crash between the two loses one event
// rather than starting a second verification for a round already handled. A pass
// that rebuilt or resynced reports nothing -- those rows are replays, and the
// watermark already covers whatever was genuinely new.
func (b *Bus) publishSettled(rec *record, replay bool) {
	if replay && !mustPublishAfterRebuild(rec) {
		return
	}
	b.watchMu.Lock()
	fn := b.watch
	b.watchMu.Unlock()
	if fn == nil {
		return
	}
	ending, ok := rec.turnEnding()
	if !ok {
		return
	}
	prior, _ := settledWatermarkOf(rec)
	if prior.Artifact == rec.ArtifactPath && ending.Seq <= prior.Published {
		return
	}
	if err := storeSettledWatermark(rec, settleWatchState{
		Published: ending.Seq,
		Artifact:  rec.ArtifactPath,
	}, rec.LastSeq); err != nil {
		return
	}
	go fn(Change{SessionID: rec.SessionID, Settled: &ending})
}

// publishAdvanced reports that one fold pass consumed new data for a session.
// It is a wake-up, not an interpreted fact: listeners re-read the unified
// Activity snapshot and decide for themselves whether a transition happened.
func (b *Bus) publishAdvanced(rec *record, advanced bool) {
	if !advanced || rec == nil || rec.SessionID == "" {
		return
	}
	b.watchMu.Lock()
	fn := b.watch
	b.watchMu.Unlock()
	if fn == nil {
		return
	}
	go fn(Change{SessionID: rec.SessionID, Advanced: true})
}

// mustPublishAfterRebuild reports that a rebuilt record holds an ending no
// watermark covers.
//
// A rebuild is not automatically a replay. The first pass over a session this
// process has never seen is a rebuild too -- there was no record to carry a
// watermark from -- and the endings it walks past are genuinely new to the
// subscriber. What makes a rebuild a replay is a watermark that already covers
// the row, and that is decided by the comparison in publishSettled, not by the
// rebuild flag.
func mustPublishAfterRebuild(rec *record) bool {
	prior, ok := settledWatermarkOf(rec)
	if !ok || prior.Artifact != rec.ArtifactPath {
		return true
	}
	ending, ok := rec.turnEnding()
	return ok && ending.Seq > prior.Published
}

// turnEnding reads the newest closed turn out of a record's outcome state.
//
// A running turn has no ending, and a record whose outcome fold has not reached
// a turn end answers none: an absent ending is "not yet", never "finished with
// no outcome".
func (r *record) turnEnding() (TurnEnding, bool) {
	entry, ok := r.Consumers[OutcomeID]
	if !ok || len(entry.State) == 0 {
		return TurnEnding{}, false
	}
	var state OutcomeState
	if json.Unmarshal(entry.State, &state) != nil {
		return TurnEnding{}, false
	}
	if state.Running || state.Last == "" {
		return TurnEnding{}, false
	}
	return TurnEnding{
		TurnID:  strconv.FormatInt(state.Turn, 10),
		Outcome: state.Last,
		Paused:  state.Paused,
		AtMs:    r.LastEventUnixMilli,
		// The identity is the turn, not the consumer's read position. A rebuild
		// replays rows, so the read position walks forward while the turn it
		// ended is the same one -- comparing positions would report every
		// rebuild as a new ending, which is the failure the watermark exists to
		// prevent.
		Seq:   state.Turn,
		Turns: state.Turns,
	}, true
}
