package sessions

import (
	"encoding/json"
	"fmt"
	"strings"
)

// KindRetry is the preview-row kind for one model-request retry record.
// Retry rows are operational state, not model-visible transcript rows.
const KindRetry = "retry"

const (
	RetryWaiting   = "waiting"
	RetryRetrying  = "retrying"
	RetryRecovered = "recovered"
	RetryCancelled = "cancelled"
	RetryExhausted = "exhausted"
	RetryFailed    = "failed"
)

// Retry is the runner-owned mirror of the neutral retry record the adapter
// converts to sessiondata.Retry. Keeping the mirror here keeps the DSH session
// format independent of the neutral package.
type Retry struct {
	Attempt    int           `json:"attempt"`
	MaxRetries int           `json:"maxRetries,omitempty"`
	Mode       string        `json:"mode,omitempty"`
	DelayMs    int64         `json:"delayMs,omitempty"`
	State      string        `json:"state"`
	StartedAt  int64         `json:"startedAt,omitempty"`
	Failure    *RetryFailure `json:"failure,omitempty"`
}

// RetryFailure is the failure a retry row carries. The provider code is only
// present when the log recorded one.
type RetryFailure struct {
	Code         string `json:"code,omitempty"`
	Message      string `json:"message,omitempty"`
	ProviderCode string `json:"providerCode,omitempty"`
}

type retryKey struct {
	Turn    int
	Step    int
	RetryID string
	ref     string
}

type retryGroup struct {
	key    retryKey
	retry  Retry
	closed bool
}

type retryFold struct {
	active  *retryGroup
	touched bool
}

type retryEventData struct {
	RetryID    string        `json:"retryId"`
	Turn       int           `json:"turn"`
	Step       int           `json:"step"`
	Provider   string        `json:"provider"`
	Mode       string        `json:"mode"`
	PolicyKey  string        `json:"policyKey"`
	Retry      int           `json:"retry"`
	MaxRetries int           `json:"maxRetries"`
	DelayMs    int64         `json:"delayMs"`
	Failure    *RetryFailure `json:"failure"`
}

type retryStartedEventData struct {
	RetryID string `json:"retryId"`
	Turn    int    `json:"turn"`
	Step    int    `json:"step"`
	Retry   int    `json:"retry"`
}

// rows projects the retry state change one event produces. Outcome rows are
// returned before the event's ordinary rows so Project stamps one ordinal
// sequence for both: a recovered/failed row shares the assistant/turn-end seq.
func (f *retryFold) rows(event Event) []Message {
	switch event.Type {
	case "llm/retry":
		f.touched = true
		return f.scheduled(event)
	case "llm/retry-started":
		f.touched = true
		return f.started(event)
	case "assistant/message":
		f.touched = true
		return f.assistantMessage(event)
	case "step/end":
		f.touched = true
		return f.stepEnd(event)
	case "turn/end":
		f.touched = true
		return f.turnEnd(event)
	}
	return nil
}

func (f *retryFold) scheduled(event Event) []Message {
	var p retryEventData
	if json.Unmarshal(event.Data, &p) != nil {
		return nil
	}
	key, ok := makeRetryKey(p.Turn, p.Step, p.RetryID)
	if !ok {
		return nil
	}
	maxRetries := p.MaxRetries
	if p.Mode == "always" {
		maxRetries = 0
	}
	group := &retryGroup{
		key: key,
		retry: Retry{
			Attempt:    p.Retry,
			MaxRetries: maxRetries,
			Mode:       p.Mode,
			DelayMs:    p.DelayMs,
			State:      RetryWaiting,
			Failure:    cloneRetryFailure(p.Failure),
		},
	}
	f.active = group
	return []Message{retryMessage(event, key, group.retry)}
}

func (f *retryFold) started(event Event) []Message {
	var p retryStartedEventData
	if json.Unmarshal(event.Data, &p) != nil {
		return nil
	}
	key, ok := makeRetryKey(p.Turn, p.Step, p.RetryID)
	if !ok {
		return nil
	}
	group := f.active
	if group == nil || group.key != key {
		// A view cut can begin after the scheduling event even though the full
		// projection normally sees it. The start event still owns a row, with
		// the fields it carries and no invented budget or failure.
		group = &retryGroup{key: key, retry: Retry{Attempt: p.Retry}}
		f.active = group
	}
	if p.Retry > 0 {
		group.retry.Attempt = p.Retry
	}
	group.retry.State = RetryRetrying
	group.retry.StartedAt = event.Time
	group.closed = false
	return []Message{retryMessage(event, key, group.retry)}
}

func (f *retryFold) assistantMessage(event Event) []Message {
	group := f.active
	if group == nil || group.closed || group.retry.State != RetryRetrying {
		return nil
	}
	retry := cloneRetry(group.retry)
	retry.State = RetryRecovered
	f.active = nil
	return []Message{retryMessage(event, group.key, retry)}
}

func (f *retryFold) stepEnd(event Event) []Message {
	group := f.active
	if group == nil {
		return nil
	}
	if turn, step, ok := stepLocation(event.Data); ok && (turn != group.key.Turn || step != group.key.Step) {
		return nil
	}
	switch group.retry.State {
	case RetryWaiting:
		return f.cancel(event, group)
	case RetryRetrying:
		// Wait for the turn's error/completion: step/end must not let a later
		// assistant row turn an interrupted attempt into recovered.
		group.closed = true
	}
	return nil
}

func (f *retryFold) turnEnd(event Event) []Message {
	group := f.active
	if group == nil {
		return nil
	}
	if turn, ok := eventTurn(event.Data); ok && turn != group.key.Turn {
		return nil
	}
	if group.retry.State == RetryWaiting {
		return f.cancel(event, group)
	}
	if group.retry.State != RetryRetrying || TurnEndKind(event) != "error" {
		f.active = nil
		return nil
	}
	retry := cloneRetry(group.retry)
	if failure := turnEndRetryFailure(event); failure != nil {
		retry.Failure = failure
	}
	retry.State = RetryFailed
	if retry.Mode == "normal" && retry.MaxRetries > 0 && retry.Attempt >= retry.MaxRetries {
		retry.State = RetryExhausted
	}
	f.active = nil
	return []Message{retryMessage(event, group.key, retry)}
}

func (f *retryFold) cancel(event Event, group *retryGroup) []Message {
	retry := cloneRetry(group.retry)
	retry.State = RetryCancelled
	f.active = nil
	return []Message{retryMessage(event, group.key, retry)}
}

func retryMessage(event Event, key retryKey, retry Retry) Message {
	return Message{
		Seq:   event.Seq,
		Time:  event.Time,
		Kind:  KindRetry,
		Ref:   key.ref,
		Retry: &retry,
	}
}

func makeRetryKey(turn, step int, retryID string) (retryKey, bool) {
	retryID = strings.TrimSpace(retryID)
	if retryID == "" {
		return retryKey{}, false
	}
	return retryKey{
		Turn:    turn,
		Step:    step,
		RetryID: retryID,
		ref:     fmt.Sprintf("retry:%d:%d:%s", turn, step, retryID),
	}, true
}

func cloneRetry(in Retry) Retry {
	out := in
	out.Failure = cloneRetryFailure(in.Failure)
	return out
}

func cloneRetryFailure(in *RetryFailure) *RetryFailure {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func mergeRetryFold(earlier, later *retryFold) *retryFold {
	if earlier == nil {
		return later
	}
	if later == nil {
		return earlier
	}
	if later.active != nil || later.touched {
		return later
	}
	return earlier
}

func stepLocation(raw json.RawMessage) (int, int, bool) {
	var data struct {
		Turn *int `json:"turn"`
		Step *int `json:"step"`
	}
	if json.Unmarshal(raw, &data) != nil || data.Turn == nil || data.Step == nil {
		return 0, 0, false
	}
	return *data.Turn, *data.Step, true
}

func eventTurn(raw json.RawMessage) (int, bool) {
	var data struct {
		Turn *int `json:"turn"`
	}
	if json.Unmarshal(raw, &data) != nil || data.Turn == nil {
		return 0, false
	}
	return *data.Turn, true
}

// turnEndRetryFailure reads the failure the ending error records. The normal
// turnEndReason reader supplies code and message; providerCode is nested on the
// same error object when the runner recorded one.
func turnEndRetryFailure(event Event) *RetryFailure {
	_, message, code := turnEndReason(event.Data)
	providerCode := ""
	var data map[string]json.RawMessage
	if json.Unmarshal(event.Data, &data) == nil && data != nil {
		if value := strings.TrimSpace(jsonString(data["providerCode"])); value != "" {
			providerCode = value
		}
		var reason map[string]json.RawMessage
		if json.Unmarshal(data["reason"], &reason) == nil && reason != nil {
			if value := strings.TrimSpace(jsonString(reason["providerCode"])); value != "" {
				providerCode = value
			}
			var nested map[string]json.RawMessage
			if json.Unmarshal(reason["error"], &nested) == nil && nested != nil {
				if value := strings.TrimSpace(jsonString(nested["providerCode"])); value != "" {
					providerCode = value
				}
			}
		}
	}
	if message == "" && code == "" && providerCode == "" {
		return nil
	}
	return &RetryFailure{Code: code, Message: message, ProviderCode: providerCode}
}
