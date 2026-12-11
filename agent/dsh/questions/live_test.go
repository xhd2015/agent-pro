package questions

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/questions"
)

// The live checks run only when a home and a session are named, because they read a
// real daemon and a real session log. They exist because the fold, the projection and
// the stream are three different readers of the same truth, and only a real session
// proves they agree.
//
//	QUESTIONS_LIVE_HOME=~/.dsh QUESTIONS_LIVE_SESSION=session-… go test ./agent/dsh/questions -run Live -v
func liveBackend(t *testing.T) (*Backend, string) {
	t.Helper()
	home := os.Getenv("QUESTIONS_LIVE_HOME")
	sessionID := os.Getenv("QUESTIONS_LIVE_SESSION")
	if home == "" || sessionID == "" {
		t.Skip("set QUESTIONS_LIVE_HOME and QUESTIONS_LIVE_SESSION to read a real session")
	}
	backend, err := New(Options{Home: home})
	if err != nil {
		t.Fatalf("backend for %s: %v", home, err)
	}
	return backend, sessionID
}

// TestLiveObserveReadsTheRecordedAsks is the read-only half of the parity check: the
// session's own log must fold into the asks it recorded, whatever the daemon published.
func TestLiveObserveReadsTheRecordedAsks(t *testing.T) {
	backend, sessionID := liveBackend(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	calls, err := backend.AskCalls(ctx, sessionID)
	if err != nil {
		t.Fatalf("ask calls: %v", err)
	}
	face, present, faceErr := backend.Projection(ctx, sessionID)
	if faceErr != nil {
		t.Fatalf("projection: %v", faceErr)
	}
	t.Logf("home=%s session=%s calls=%d projection=%v active=%d settled=%d",
		backend.Home(), sessionID, len(calls), present, len(face.Active), len(face.Settled))
	for _, call := range calls {
		t.Logf("  call=%s items=%d result=%v pending=%v answers=%d",
			call.CallID, len(call.Items), call.HasResult, call.Pending, len(call.Answers))
	}
	if len(calls) == 0 {
		t.Skip("this session recorded no ask_user_question call")
	}
	// Every call the record holds must name at least one question: a card with no
	// questions could never have been answered.
	for _, call := range calls {
		if call.CallID == "" || len(call.Items) == 0 {
			t.Fatalf("call = %+v", call)
		}
	}
}

// TestLiveAnswerClassifiesARefusal proves the classification against a real daemon: a
// batch for a call that is not open is refused as such, and never reported as a
// transport failure — which is what made the old wording mislead.
func TestLiveAnswerClassifiesARefusal(t *testing.T) {
	backend, sessionID := liveBackend(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	calls, err := backend.AskCalls(ctx, sessionID)
	if err != nil {
		t.Fatalf("ask calls: %v", err)
	}
	var closed *questions.Call
	for index := range calls {
		if calls[index].HasResult && !calls[index].Pending {
			closed = &calls[index]
			break
		}
	}
	if closed == nil {
		t.Skip("this session has no answered call to refuse")
	}
	answers := make([]questions.Answer, 0, len(closed.Items))
	for _, item := range closed.Items {
		answers = append(answers, questions.Answer{ID: item.ID, Selected: []string{}})
	}
	client := questions.New(backend)
	client.SetOptions(questions.Options{Quiet: 200 * time.Millisecond, Total: time.Second, Confirm: time.Second})
	_, answerErr := client.Answer(ctx, backend.Home(), sessionID, closed.CallID, answers)
	if answerErr == nil {
		t.Fatal("an answered call accepted another batch")
	}
	var notOpen *questions.NotOpenError
	if !errors.As(answerErr, &notOpen) {
		t.Fatalf("err = %v, want a classified refusal", answerErr)
	}
	t.Logf("refused as %q with %d recorded answers", notOpen.State, len(notOpen.Answers))
}

// TestLiveAuthenticatedStreamOpensWithTheOperatorCookie is the authenticated half.
//
// A daemon started with a token refuses the event stream until the client exchanges that
// token for an operator cookie, and the same cookie is what a forwarded result must carry
// to be accepted. Naming the origin and token drives exactly that path:
//
//	QUESTIONS_LIVE_HOME=… QUESTIONS_LIVE_ORIGIN=http://127.0.0.1:8399 QUESTIONS_LIVE_TOKEN=… \
//	  go test ./agent/dsh/questions -run Authenticated -v
func TestLiveAuthenticatedStreamOpensWithTheOperatorCookie(t *testing.T) {
	origin := os.Getenv("QUESTIONS_LIVE_ORIGIN")
	token := os.Getenv("QUESTIONS_LIVE_TOKEN")
	home := os.Getenv("QUESTIONS_LIVE_HOME")
	if origin == "" || home == "" {
		t.Skip("set QUESTIONS_LIVE_HOME and QUESTIONS_LIVE_ORIGIN to read an authenticated daemon")
	}
	backend, err := New(Options{Home: home, Client: &web.Client{ReadListen: func() (web.Listen, error) {
		return web.Listen{Origin: origin, Token: token}, nil
	}}})
	if err != nil {
		t.Fatalf("backend: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := backend.Events(ctx)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	defer stream.Close()
	// Nothing is waiting on a fresh daemon, so the read ends without a frame. What this
	// proves is that the stream opened at all: without the cookie the handshake is refused.
	if frame, err := stream.Next(ctx); err == nil {
		t.Fatalf("a fresh daemon delivered a question: %+v", frame)
	}

	// The same daemon must refuse a client that has no token to exchange.
	anonymous, err := New(Options{Home: home, Client: &web.Client{ReadListen: func() (web.Listen, error) {
		return web.Listen{Origin: origin}, nil
	}}})
	if err != nil {
		t.Fatalf("anonymous backend: %v", err)
	}
	if _, err := anonymous.Events(ctx); err == nil {
		t.Fatal("an authenticated daemon opened the event stream without a token")
	}
}
