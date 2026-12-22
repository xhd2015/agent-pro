package sessionadapter

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type activityPublisherAdapter struct {
	subscribeAdapter
	publishes bool
}

func (a *activityPublisherAdapter) PublishesActivityEvents() bool { return a.publishes }

func TestSubscriptionCapabilitiesReportActivityEventsOnlyWhenDeclared(t *testing.T) {
	plain := &subscribeAdapter{}
	if caps := SubscriptionCapabilitiesOf(plain); !caps.Subscribe || caps.ActivityEvents {
		t.Fatalf("plain subscriber advertised activity events: %+v", caps)
	}
	declared := &activityPublisherAdapter{publishes: true}
	if caps := SubscriptionCapabilitiesOf(declared); !caps.Subscribe || !caps.ActivityEvents {
		t.Fatalf("declared publisher was not reported: %+v", caps)
	}
	declined := &activityPublisherAdapter{publishes: false}
	if caps := SubscriptionCapabilitiesOf(declined); caps.ActivityEvents {
		t.Fatalf("declined publisher advertised activity events: %+v", caps)
	}
	// The capability gate is not inferred from EventSubscriber itself.
	if caps := SubscriptionCapabilitiesOf(&fakeAdapter{}); caps.ActivityEvents {
		t.Fatalf("non-subscriber advertised activity events: %+v", caps)
	}
}

func TestSubscribeOptionsActivityChangedIsASeparateKind(t *testing.T) {
	opts := sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{sessiondata.EventKindActivityChanged}}
	ev := sessiondata.ActivityChangedEvent{
		SessionID: "s-1",
		From:      sessiondata.Source{ID: "dsh"},
		Snapshot:  sessiondata.Snapshot{Kind: sessiondata.Waiting, Live: true},
	}
	if !opts.Allows(ev.Kind()) {
		t.Fatal("selected ActivityChanged kind was rejected")
	}
	if opts.Allows(sessiondata.EventKindTurnSettled) {
		t.Fatal("TurnSettled passed an ActivityChanged-only filter")
	}
}
