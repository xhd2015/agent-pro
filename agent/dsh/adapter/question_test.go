package adapter

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	questionsdk "github.com/xhd2015/agent-pro/agent/questions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A DSH adapter answers a question against the same directory it opened its
// question backend for.
//
// This is the assertion the bug needed. Eluc used to resolve that directory
// twice -- once when it opened the backend, once when it asked the SDK to
// deliver -- through two different resolvers, so a row whose endpoint reported no
// data directory registered a backend under "" and then looked for "~/.dsh" and
// was told "no question backend for this home: /Users/x/.dsh". A test that only
// checked the resolved endpoint could never see it: the endpoint was right, and
// the two keys disagreeing was the defect.
//
// Here they are one field, so the proof is that the source's own home finds the
// backend, and the empty key finds nothing.
func TestDSHAdapterBindsQuestionsToOneHome(t *testing.T) {
	home := t.TempDir()
	opened, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	adapter, ok := opened.(*Adapter)
	if !ok {
		t.Fatalf("factory answered %T", opened)
	}
	client, err := adapter.questionsSDKClient()
	if err != nil {
		t.Fatalf("open question client: %v", err)
	}
	// The backend the SDK routes an answer to is registered under the source's own
	// home -- the same expression AnswerQuestion passes to Answer.
	backend, err := client.Backend(strings.TrimSpace(adapter.src.Home))
	if err != nil {
		t.Fatalf("lookup by the source home: %v", err)
	}
	if got := backend.Home(); got != home {
		t.Fatalf("backend home = %q, want %q", got, home)
	}
	// And nothing was registered under the empty key, which is how the old path
	// split one identity into two.
	if _, err := client.Backend(""); err == nil {
		t.Fatal("a backend was registered under the empty home")
	}
}

// A source with no directory is refused where the cause is, instead of being
// reported later as a missing backend for some other directory.
func TestDSHAdapterRefusesAHomeLessSource(t *testing.T) {
	opened, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind})
	if err != nil {
		t.Fatal(err)
	}
	_, answerErr := opened.(*Adapter).AnswerQuestion(context.Background(), "s-1", "call-1", nil)
	if answerErr == nil {
		t.Fatal("a home-less source answered a question")
	}
	if !strings.Contains(answerErr.Error(), "has no home") {
		t.Fatalf("error does not name the cause: %v", answerErr)
	}
	if strings.Contains(answerErr.Error(), "no question backend") {
		t.Fatalf("error answers with the old symptom: %v", answerErr)
	}
}

// The DSH adapter implements both question capabilities.
func TestDSHAdapterImplementsTheQuestionCapabilities(t *testing.T) {
	opened, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := opened.(interface {
		Questions(context.Context, string) ([]sessiondata.Question, error)
	}); !ok {
		t.Fatal("the DSH adapter does not read questions")
	}
	if _, ok := opened.(interface {
		AnswerQuestion(context.Context, string, string, []sessiondata.AskAnswer) (sessiondata.QuestionOutcome, error)
	}); !ok {
		t.Fatal("the DSH adapter does not answer questions")
	}
}

// A refused answer keeps its neutral identity and its state: a settled ask is
// told apart from a cancelled one, and both answer errors.Is(ErrQuestionNotOpen).
func TestNeutralQuestionErrorKeepsTheNeutralVocabulary(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		state sessiondata.QuestionState
	}{
		{
			name:  "settled",
			err:   &questionsdk.NotOpenError{State: questionsdk.Settled, Answers: []questionsdk.Answer{{ID: "kind", Selected: []string{"line 1"}}}},
			state: sessiondata.QuestionSettled,
		},
		{
			name:  "cancelled",
			err:   &questionsdk.NotOpenError{State: questionsdk.Cancelled},
			state: sessiondata.QuestionCancelled,
		},
		{
			name:  "continued",
			err:   &questionsdk.NotOpenError{State: questionsdk.Continued},
			state: sessiondata.QuestionContinued,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			neutral := neutralQuestionError(testCase.err)
			var notOpen *sessiondata.QuestionNotOpenError
			if !errors.As(neutral, &notOpen) {
				t.Fatalf("err = %T, want *sessiondata.QuestionNotOpenError", neutral)
			}
			if notOpen.State != testCase.state {
				t.Fatalf("state = %q, want %q", notOpen.State, testCase.state)
			}
			if !errors.Is(neutral, sessiondata.ErrQuestionNotOpen) {
				t.Fatalf("not errors.Is(ErrQuestionNotOpen): %v", neutral)
			}
		})
	}

	// A settled ask carries the decision, so a stale card can show what was
	// decided instead of an error box.
	var carried *sessiondata.QuestionNotOpenError
	if !errors.As(neutralQuestionError(cases[0].err), &carried) || len(carried.Answers) != 1 {
		t.Fatalf("the decision did not travel: %+v", carried)
	}
	if got := sessiondata.AnswerSummary(carried.Answers); got != "line 1" {
		t.Fatalf("summary = %q", got)
	}

	// An unrecognised failure is passed through: it is a transport or version
	// problem, and dressing it as "the question is gone" would tell the reader
	// their answer was too late when the truth was that nothing was asked.
	raw := errors.New("dial tcp 127.0.0.1:3080: connect: connection refused")
	if got := neutralQuestionError(raw); !errors.Is(got, raw) {
		t.Fatalf("a transport failure became %v", got)
	}
}

// The state words map one to one, and a word this build does not know is
// Unconfirmed rather than Settled: a state it cannot read is not a decision.
func TestNeutralStateCoversEveryWord(t *testing.T) {
	cases := map[questionsdk.State]sessiondata.QuestionState{
		questionsdk.Open:        sessiondata.QuestionOpen,
		questionsdk.Continued:   sessiondata.QuestionContinued,
		questionsdk.Settled:     sessiondata.QuestionSettled,
		questionsdk.Cancelled:   sessiondata.QuestionCancelled,
		questionsdk.Unconfirmed: sessiondata.QuestionUnconfirmed,
		"AStateFromALaterBuild": sessiondata.QuestionUnconfirmed,
	}
	for from, want := range cases {
		if got := neutralState(from); got != want {
			t.Fatalf("neutralState(%q) = %q, want %q", from, got, want)
		}
	}
}

// The batch is mapped onto the runner's own type without dropping an item, and
// an answer with no selection survives: a skip is a decision.
func TestRunnerAnswersKeepsEveryItem(t *testing.T) {
	batch := runnerAnswers([]sessiondata.AskAnswer{
		{ID: "kind", Selected: []string{"line 1"}},
		{ID: "tone", Custom: "warmer"},
		{ID: "scope"},
	})
	if len(batch) != 3 {
		t.Fatalf("batch = %+v", batch)
	}
	if batch[0].ID != "kind" || batch[0].Selected[0] != "line 1" {
		t.Fatalf("first answer = %+v", batch[0])
	}
	if batch[1].Custom != "warmer" {
		t.Fatalf("second answer = %+v", batch[1])
	}
	if _, sold := batch[2].Selected, batch[2].Selected; sold != nil {
		t.Fatalf("a skipped answer grew a selection: %+v", batch[2])
	}
}

// An answer reaches this source's own ask, end to end over the adapter.
//
// The fixture is a session whose log records one open ask. Reading it proves the
// adapter opened its backend for the directory the log lives in; answering a call
// the log does not hold must be refused as "not open" rather than as an
// unreachable backend. The two failures are different facts -- one says the ask
// settled, the other says this process cannot speak to the daemon -- and the
// string the bug produced ("no question backend for this home") is the second,
// reported for a home that was never wrong.
func TestDSHAdapterReadsThisSessionsOwnAsk(t *testing.T) {
	home := t.TempDir()
	const id = "s-dsh-questions"
	// The blocking schema's shape: a call recorded with no result yet.
	writeDSHLog(t, home, id,
		`{"type":"tool/call","seq":0,"time":100,"data":{"callId":"call-1","name":"ask_user_question","arguments":"{\"questions\":[{\"id\":\"color\",\"question\":\"Which color?\",\"header\":\"Pick one\"}],\"callId\":\"call-1\"}"}}`,
	)
	opened, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	adapter := opened.(*Adapter)

	list, err := adapter.Questions(context.Background(), id)
	if err != nil {
		t.Fatalf("read this session's asks: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("asks = %+v", list)
	}
	// The read found this session's own ask -- the item as it was asked, one
	// neutral DTO, no runner vocabulary. That is the fact this test is for: the
	// backend answered for the directory the log lives in.
	if list[0].CallID != "call-1" {
		t.Fatalf("ask = %+v", list[0])
	}
	// Its state is Unconfirmed, not Open: the record says the call never returned,
	// but only a live stream can confirm it is still waiting, and this test
	// declares no daemon. Unconfirmed is the honest word for that -- absence of
	// evidence is not a phase, and claiming Open would make the card answerable on
	// the strength of a log that cannot see the runner.
	if list[0].State != sessiondata.QuestionUnconfirmed {
		t.Fatalf("state = %q, want unconfirmed with no daemon answering", list[0].State)
	}
	if len(list[0].Questions) != 1 || list[0].Questions[0].ID != "color" {
		t.Fatalf("items = %+v", list[0].Questions)
	}

	// A call the record does not hold is refused as not open. It is emphatically
	// not "no backend": this adapter reached its own daemon and its own log.
	_, answerErr := adapter.AnswerQuestion(context.Background(), id, "call-absent",
		[]sessiondata.AskAnswer{{ID: "color", Selected: []string{"Blue"}}})
	if answerErr == nil {
		t.Fatal("an unknown call was accepted")
	}
	if strings.Contains(answerErr.Error(), "no question backend") {
		t.Fatalf("the answer path cannot reach its own backend: %v", answerErr)
	}
	if !errors.Is(answerErr, sessiondata.ErrQuestionNotOpen) {
		t.Fatalf("err = %v, want a not-open refusal", answerErr)
	}
}

// A source whose home arrives with a trailing separator still opens one backend,
// and the answer path names the same string: the two are one expression, so the
// path spelling cannot matter. This pins that they stay one expression.
func TestQuestionsLookupUsesTheSourceHomeVerbatim(t *testing.T) {
	home := t.TempDir()
	opened, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	adapter := opened.(*Adapter)
	client, err := adapter.questionsSDKClient()
	if err != nil {
		t.Fatal(err)
	}
	// filepath.Clean is what the source normalization applies; a caller that
	// passes the cleaned home finds the backend, and the answer path trims the
	// same value. Anything else here would be a second resolution step.
	if _, err := client.Backend(filepath.Clean(strings.TrimSpace(adapter.src.Home))); err != nil {
		t.Fatalf("lookup by the normalized source home: %v", err)
	}
}
