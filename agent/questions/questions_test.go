package questions

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

// fakeBackend is one DSH home that a test drives directly.
//
// It records what the answer path posted, which is the only way to prove that a
// refused answer was never sent — the whole point of proving identity before posting.
type fakeBackend struct {
	home    string
	calls   []Call
	face    Face
	hasFace bool
	frames  []Frame

	mu        sync.Mutex
	posted    []posted
	lateCalls []lateCall

	// settleOnPost makes a posted batch appear in the record, which is what a real
	// daemon does when it accepts one.
	settleOnPost bool
	// lateSettles makes a late reply settle the projection.
	lateSettles bool
	// flipOnEvents makes opening the event stream turn the call pending, which is how a
	// window that closes during the probe looks to a reader.
	flipOnEvents bool
}

// posted is one waterfall answer a test can inspect.
type posted struct {
	eventID string
	answers []Answer
}

// lateCall is one late-reply RPC a test can inspect.
type lateCall struct {
	sessionID string
	callID    string
	answers   []Answer
}

func (f *fakeBackend) Home() string { return f.home }

func (f *fakeBackend) Projection(_ context.Context, _ string) (Face, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.face, f.hasFace, nil
}

func (f *fakeBackend) AskCalls(_ context.Context, _ string) ([]Call, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := make([]Call, len(f.calls))
	copy(calls, f.calls)
	return calls, nil
}

func (f *fakeBackend) Events(_ context.Context) (Stream, error) {
	f.mu.Lock()
	if f.flipOnEvents {
		for index := range f.calls {
			if !f.calls[index].HasResult {
				f.calls[index].HasResult = true
				f.calls[index].Pending = true
			}
		}
		f.flipOnEvents = false
	}
	frames := make([]Frame, len(f.frames))
	copy(frames, f.frames)
	f.mu.Unlock()
	return &fakeStream{backend: f, frames: frames}, nil
}

func (f *fakeBackend) AnswerLate(_ context.Context, sessionID, callID string, answers []Answer) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lateCalls = append(f.lateCalls, lateCall{sessionID: sessionID, callID: callID, answers: answers})
	if f.lateSettles {
		f.face.Settled = append(f.face.Settled, Question{CallID: callID, State: Settled, Answers: answers})
		f.face.Active = filterActive(f.face.Active, callID)
	}
	return true, nil
}

// fakeStream serves the backend's frames, then blocks until it is closed: a real
// stream stays open after its replay.
type fakeStream struct {
	backend *fakeBackend
	frames  []Frame
	index   int
	closed  bool
}

func (s *fakeStream) Next(ctx context.Context) (Frame, error) {
	if s.index < len(s.frames) {
		frame := s.frames[s.index]
		s.index++
		return frame, nil
	}
	select {
	case <-ctx.Done():
		return Frame{}, ctx.Err()
	case <-time.After(50 * time.Millisecond):
		return Frame{}, io.EOF
	}
}

func (s *fakeStream) Result(_ context.Context, eventID string, answers []Answer) error {
	s.backend.mu.Lock()
	defer s.backend.mu.Unlock()
	s.backend.posted = append(s.backend.posted, posted{eventID: eventID, answers: answers})
	if !s.backend.settleOnPost {
		return nil
	}
	for index := range s.backend.calls {
		if s.backend.calls[index].CallID != s.backend.frameCallID(eventID) {
			continue
		}
		s.backend.calls[index].HasResult = true
		s.backend.calls[index].Answers = answers
	}
	return nil
}

func (s *fakeStream) Reject(_ context.Context, eventID, code string) error {
	s.backend.mu.Lock()
	defer s.backend.mu.Unlock()
	s.backend.posted = append(s.backend.posted, posted{eventID: eventID + "|" + code})
	return nil
}

func (s *fakeStream) Close() error {
	s.closed = true
	return nil
}

// frameCallID reports the call a frame belongs to, for the settle imitation.
//
// A blocking frame carries no call id, so the frame that matched is the one whose
// questions equal the first in-flight call's -- which is exactly how the identity rule
// finds it.
func (f *fakeBackend) frameCallID(eventID string) string {
	for _, frame := range f.frames {
		if frame.EventID != eventID {
			continue
		}
		if frame.WaitCallID != "" {
			return frame.WaitCallID
		}
		for _, call := range f.calls {
			if sameItems(call.Items, frame.Items) {
				return call.CallID
			}
		}
	}
	return ""
}

// filterActive drops one call from a list of active questions.
func filterActive(active []Question, callID string) []Question {
	kept := make([]Question, 0, len(active))
	for _, question := range active {
		if question.CallID == callID {
			continue
		}
		kept = append(kept, question)
	}
	return kept
}

// testOptions are short enough to keep a failure fast and long enough to be stable.
func testOptions() Options {
	return Options{Quiet: 20 * time.Millisecond, Total: 60 * time.Millisecond, Confirm: 60 * time.Millisecond}
}

// colorItems is one ask, used by most cases.
func colorItems() []Item {
	return []Item{{
		ID: "color", Question: "Which color?", Header: "Pick one",
		Options: []Option{{Label: "Blue", Description: "calm"}, {Label: "Green"}},
	}}
}

const colorArguments = "color"

// oneOpenCall is a backend holding one blocking ask that never returned.
func oneOpenCall(home string, frames ...Frame) *fakeBackend {
	return &fakeBackend{
		home:   home,
		calls:  []Call{{CallID: "call-1", Items: colorItems()}},
		frames: frames,
	}
}

// matchingFrame is the live frame of that ask.
func matchingFrame() Frame {
	return Frame{EventID: "ev-1", AgentID: "session-1", Items: colorItems()}
}

// TestAnswerPostsOnTheLiveWaterfallWhileTheCallIsOpen is the blocking schema's route:
// the call never returned, so the waterfall is the only answer.
func TestAnswerPostsOnTheLiveWaterfallWhileTheCallIsOpen(t *testing.T) {
	backend := oneOpenCall("/home/.dsh", matchingFrame())
	backend.settleOnPost = true
	client := New(backend)
	client.SetOptions(testOptions())

	outcome, err := client.Answer(context.Background(), backend.home, "session-1", "call-1",
		[]Answer{{ID: "color", Selected: []string{"Green"}}})
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if outcome.Kind != OutcomeConfirmed {
		t.Fatalf("kind = %q, want %q", outcome.Kind, OutcomeConfirmed)
	}
	if len(backend.posted) != 1 || backend.posted[0].eventID != "ev-1" {
		t.Fatalf("posted = %+v", backend.posted)
	}
	if got := backend.posted[0].answers[0].Selected; len(got) != 1 || got[0] != "Green" {
		t.Fatalf("posted answers = %+v", backend.posted[0].answers)
	}
}

// TestAnswerNeverPostsAFrameForAnotherAsk is the identity rule that matters most: a
// live frame whose questions are not the card's belongs to a different ask, and handing
// it this batch would answer the wrong question.
func TestAnswerNeverPostsAFrameForAnotherAsk(t *testing.T) {
	other := Frame{EventID: "ev-2", AgentID: "session-1", Items: []Item{{ID: "size", Question: "Which size?"}}}
	backend := oneOpenCall("/home/.dsh", other)
	client := New(backend)
	client.SetOptions(testOptions())

	outcome, err := client.Answer(context.Background(), backend.home, "session-1", "call-1",
		[]Answer{{ID: "color", Selected: []string{"Green"}}})
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if outcome.Kind != OutcomeUnconfirmed {
		t.Fatalf("kind = %q, want %q", outcome.Kind, OutcomeUnconfirmed)
	}
	if len(backend.posted) != 0 {
		t.Fatalf("a batch was posted for another ask: %+v", backend.posted)
	}
}

// TestAnswerRefusesTwoInFlightAsks keeps a batch from being attributed by luck.
func TestAnswerRefusesTwoInFlightAsks(t *testing.T) {
	backend := &fakeBackend{
		home: "/home/.dsh",
		calls: []Call{
			{CallID: "call-1", Items: colorItems()},
			{CallID: "call-2", Items: colorItems()},
		},
		frames: []Frame{matchingFrame()},
	}
	client := New(backend)
	client.SetOptions(testOptions())

	_, err := client.Answer(context.Background(), backend.home, "session-1", "call-1",
		[]Answer{{ID: "color", Selected: []string{"Green"}}})
	if !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("err = %v, want ErrAmbiguous", err)
	}
	if len(backend.posted) != 0 {
		t.Fatalf("posted = %+v", backend.posted)
	}
}

// TestAnswerRefusesACallTheRecordDoesNotHold covers an unknown id.
func TestAnswerRefusesACallTheRecordDoesNotHold(t *testing.T) {
	backend := oneOpenCall("/home/.dsh", matchingFrame())
	client := New(backend)
	client.SetOptions(testOptions())

	_, err := client.Answer(context.Background(), backend.home, "session-1", "call-missing",
		[]Answer{{ID: "color", Selected: []string{"Green"}}})
	if !errors.Is(err, ErrNotOpen) {
		t.Fatalf("err = %v, want ErrNotOpen", err)
	}
}

// TestAnswerReportsAnAnsweredCallWithItsAnswers lets a stale card show what was decided.
func TestAnswerReportsAnAnsweredCallWithItsAnswers(t *testing.T) {
	already := []Answer{{ID: "color", Selected: []string{"Blue"}}}
	backend := &fakeBackend{
		home:  "/home/.dsh",
		calls: []Call{{CallID: "call-1", Items: colorItems(), HasResult: true, Answers: already}},
	}
	client := New(backend)
	client.SetOptions(testOptions())

	_, err := client.Answer(context.Background(), backend.home, "session-1", "call-1",
		[]Answer{{ID: "color", Selected: []string{"Green"}}})
	var notOpen *NotOpenError
	if !errors.As(err, &notOpen) {
		t.Fatalf("err = %v, want *NotOpenError", err)
	}
	if notOpen.State != Settled || len(notOpen.Answers) != 1 || notOpen.Answers[0].Selected[0] != "Blue" {
		t.Fatalf("notOpen = %+v", notOpen)
	}
	if len(backend.posted) != 0 {
		t.Fatalf("an answered call was posted to: %+v", backend.posted)
	}
}

// TestAnswerUsesTheLateRouteForAContinuedQuestion is the timed schema's route: the call
// returned pending, so the batch goes through the RPC the projection authorizes.
func TestAnswerUsesTheLateRouteForAContinuedQuestion(t *testing.T) {
	backend := &fakeBackend{
		home:        "/home/.dsh",
		calls:       []Call{{CallID: "call-1", Items: colorItems(), HasResult: true, Pending: true}},
		hasFace:     true,
		face:        Face{Active: []Question{{CallID: "call-1", State: Continued, Items: colorItems()}}},
		lateSettles: true,
	}
	client := New(backend)
	client.SetOptions(testOptions())

	outcome, err := client.Answer(context.Background(), backend.home, "session-1", "call-1",
		[]Answer{{ID: "color", Selected: []string{"Green"}, Custom: "notes"}})
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if outcome.Kind != OutcomeConfirmed {
		t.Fatalf("kind = %q, want %q", outcome.Kind, OutcomeConfirmed)
	}
	if len(backend.lateCalls) != 1 {
		t.Fatalf("late calls = %+v", backend.lateCalls)
	}
	if got := backend.lateCalls[0].answers[0]; got.Custom != "notes" {
		t.Fatalf("late answer = %+v", got)
	}
	if len(backend.posted) != 0 {
		t.Fatalf("a continued question was also posted to the waterfall: %+v", backend.posted)
	}
}

// TestAnswerQueuesALateReplyTheTurnHasNotAdmitted keeps a queued reply from being
// reported as a recorded answer.
func TestAnswerQueuesALateReplyTheTurnHasNotAdmitted(t *testing.T) {
	backend := &fakeBackend{
		home:    "/home/.dsh",
		calls:   []Call{{CallID: "call-1", Items: colorItems(), HasResult: true, Pending: true}},
		hasFace: true,
		face:    Face{Active: []Question{{CallID: "call-1", State: Continued, Items: colorItems()}}},
	}
	client := New(backend)
	client.SetOptions(testOptions())

	outcome, err := client.Answer(context.Background(), backend.home, "session-1", "call-1",
		[]Answer{{ID: "color", Selected: []string{"Green"}}})
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if outcome.Kind != OutcomeQueued {
		t.Fatalf("kind = %q, want %q", outcome.Kind, OutcomeQueued)
	}
}

// TestAnswerDoesNotReadSilenceAsSettled pins the protocol's missing marker: a bounded
// read that ends without the frame is unknown, not "already answered".
func TestAnswerDoesNotReadSilenceAsSettled(t *testing.T) {
	backend := oneOpenCall("/home/.dsh")
	client := New(backend)
	client.SetOptions(testOptions())

	outcome, err := client.Answer(context.Background(), backend.home, "session-1", "call-1",
		[]Answer{{ID: "color", Selected: []string{"Green"}}})
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if outcome.Kind != OutcomeUnconfirmed {
		t.Fatalf("kind = %q, want %q", outcome.Kind, OutcomeUnconfirmed)
	}
}

// TestAnswerRefusesABatchThatMissesAQuestion checks the batch before either route.
func TestAnswerRefusesABatchThatMissesAQuestion(t *testing.T) {
	backend := oneOpenCall("/home/.dsh", matchingFrame())
	client := New(backend)
	client.SetOptions(testOptions())

	_, err := client.Answer(context.Background(), backend.home, "session-1", "call-1", nil)
	if !errors.Is(err, ErrIncompleteBatch) {
		t.Fatalf("err = %v, want ErrIncompleteBatch", err)
	}
	if len(backend.posted) != 0 {
		t.Fatalf("posted = %+v", backend.posted)
	}
}

// TestObserveMergesTheProjectionOverTheRecord keeps a settled question settled even
// when the record still looks open to a partial reader.
func TestObserveMergesTheProjectionOverTheRecord(t *testing.T) {
	backend := &fakeBackend{
		home:    "/home/.dsh",
		calls:   []Call{{CallID: "call-1", Items: colorItems()}},
		hasFace: true,
		face: Face{Settled: []Question{{
			CallID: "call-1", State: Settled, Answers: []Answer{{ID: "color", Selected: []string{"Blue"}}},
		}}},
	}
	client := New(backend)
	client.SetOptions(testOptions())

	observed, err := client.Observe(context.Background(), backend.home, "session-1")
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if len(observed) != 1 || observed[0].State != Settled {
		t.Fatalf("observed = %+v", observed)
	}
	if observed[0].Origin != FromProjection || len(observed[0].Answers) != 1 {
		t.Fatalf("observed = %+v", observed[0])
	}
}

// TestFindFrameIdentifiesByContentForTheBlockingSchema covers the case DSH's blocking
// schema forces: no call id on the frame, so the questions are the identity.
func TestFindFrameIdentifiesByContentForTheBlockingSchema(t *testing.T) {
	frames := []Frame{
		{EventID: "ev-other", AgentID: "session-1", Items: []Item{{ID: "size", Question: "Size?"}}},
		matchingFrame(),
	}
	frame, ok := findFrame(frames, "/home/.dsh", "session-1", "call-1", colorItems())
	if !ok || frame.EventID != "ev-1" {
		t.Fatalf("frame = %+v ok=%v", frame, ok)
	}
	if _, ok := findFrame(frames, "/home/.dsh", "session-2", "call-1", colorItems()); ok {
		t.Fatal("a frame from another session was accepted")
	}
	changed := colorItems()
	changed[0].Options[0].Description = "different"
	if _, ok := findFrame(frames, "/home/.dsh", "session-1", "call-1", changed); ok {
		t.Fatal("a frame whose options differ was accepted")
	}
}

// TestValidateBatch pins the batch rule both routes share.
func TestValidateBatch(t *testing.T) {
	items := []Item{{ID: "a"}, {ID: "b"}}
	if err := ValidateBatch(items, []Answer{{ID: "a"}, {ID: "b"}}); err != nil {
		t.Fatalf("valid batch: %v", err)
	}
	if err := ValidateBatch(items, []Answer{{ID: "a"}}); !errors.Is(err, ErrIncompleteBatch) {
		t.Fatalf("partial: %v", err)
	}
	if err := ValidateBatch(items, []Answer{{ID: "a"}, {ID: "a"}}); !errors.Is(err, ErrIncompleteBatch) {
		t.Fatalf("duplicate: %v", err)
	}
}

// TestAnswerKeepsTheBatchWhenTheWindowClosesDuringTheProbe is the race the late route
// must survive: the record said open, the probe found no frame because the window had
// just closed, and the answer now has to travel the late route.
//
// The batch is the user's, not an empty placeholder: the daemon rejects a batch that does
// not name each question once, so sending nothing would lose the choice — and report it
// as queued.
func TestAnswerKeepsTheBatchWhenTheWindowClosesDuringTheProbe(t *testing.T) {
	backend := &fakeBackend{
		home:  "/home/.dsh",
		calls: []Call{{CallID: "call-1", Items: colorItems()}},
		// The projection still says open when the answer starts, so the live route is
		// chosen; the flip happens as the probe opens.
		hasFace:      true,
		face:         Face{Active: []Question{{CallID: "call-1", State: Open, Items: colorItems()}}},
		flipOnEvents: true,
		lateSettles:  true,
	}
	client := New(backend)
	client.SetOptions(testOptions())

	submitted := []Answer{{ID: "color", Selected: []string{"Blue"}, Custom: "and keep the notes"}}
	outcome, err := client.Answer(context.Background(), backend.home, "session-1", "call-1", submitted)
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if len(backend.lateCalls) != 1 {
		t.Fatalf("the late route was not taken: late=%+v posted=%+v", backend.lateCalls, backend.posted)
	}
	delivered := backend.lateCalls[0].answers
	if len(delivered) != 1 {
		t.Fatalf("late batch = %+v, want the one answer", delivered)
	}
	if delivered[0].ID != "color" || len(delivered[0].Selected) != 1 || delivered[0].Selected[0] != "Blue" {
		t.Fatalf("late batch lost the selection: %+v", delivered[0])
	}
	if delivered[0].Custom != "and keep the notes" {
		t.Fatalf("late batch lost the custom text: %+v", delivered[0])
	}
	if len(backend.posted) != 0 {
		t.Fatalf("the batch was also posted to a waterfall: %+v", backend.posted)
	}
	if outcome.Kind != OutcomeConfirmed && outcome.Kind != OutcomeQueued {
		t.Fatalf("kind = %q, want confirmed or queued", outcome.Kind)
	}
}

// TestAnswerKeepsTheBatchWhenTheFrameWasNeverDelivered covers the same race without the
// projection: no face, no frame, and the record turns pending during the probe.
func TestAnswerKeepsTheBatchWhenTheFrameWasNeverDelivered(t *testing.T) {
	backend := &fakeBackend{
		home:         "/home/.dsh",
		calls:        []Call{{CallID: "call-1", Items: colorItems()}},
		flipOnEvents: true,
		lateSettles:  true,
	}
	client := New(backend)
	client.SetOptions(testOptions())

	submitted := []Answer{{ID: "color", Selected: []string{"Green"}, Custom: "custom only"}}
	if _, err := client.Answer(context.Background(), backend.home, "session-1", "call-1", submitted); err != nil {
		t.Fatalf("answer: %v", err)
	}
	if len(backend.lateCalls) != 1 || len(backend.lateCalls[0].answers) != 1 {
		t.Fatalf("late calls = %+v", backend.lateCalls)
	}
	if got := backend.lateCalls[0].answers[0]; got.Selected[0] != "Green" || got.Custom != "custom only" {
		t.Fatalf("late batch = %+v", got)
	}
}
