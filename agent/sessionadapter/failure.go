package sessionadapter

import (
	"context"
	"errors"
	"net"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// FailureClassOf reports the runner-neutral class of a refusal or failure: what
// a caller maps its own status and retry behaviour from.
//
// It reads the class a Refusal states, else the neutral sentinel the error
// wraps, else a transport or cancellation failure is unavailable; an error it
// cannot place is also unavailable (the runner did not give a useful answer).
// It never reads an error's message text: a runner may reword that, and the
// class is a property of the error's type.
func FailureClassOf(err error) sessiondata.FailureClass {
	if err == nil {
		return sessiondata.FailureUnavailable
	}
	var refusal *sessiondata.Refusal
	if errors.As(err, &refusal) && refusal != nil && refusal.Class != "" {
		return refusal.Class
	}
	for _, group := range failureClassGroups {
		for _, target := range group.targets {
			if errors.Is(err, target) {
				return group.class
			}
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return sessiondata.FailureUnavailable
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return sessiondata.FailureUnavailable
	}
	return sessiondata.FailureUnavailable
}

// failureClassGroups assigns every neutral sentinel this contract defines to
// its class. A precise situation still branches through errors.Is on the
// sentinel; the class is only the coarse answer a caller maps to a status.
var failureClassGroups = []struct {
	class   sessiondata.FailureClass
	targets []error
}{
	{sessiondata.FailureInvalidRequest, []error{
		sessiondata.ErrWithdrawNotUserMessage,
		sessiondata.ErrEditRejected,
		sessiondata.ErrEditFailed,
		sessiondata.ErrInjectFailed,
		sessiondata.ErrForkSameCheckout,
		sessiondata.ErrApprovalTimeoutInvalid,
		sessiondata.ErrCommandUnknown,
		sessiondata.ErrCommandRefused,
		sessiondata.ErrCompactionRulesInvalid,
		sessiondata.ErrPermissionPresetUnknown,
		sessiondata.ErrQuestionAmbiguous,
		sessiondata.ErrQuestionBatchIncomplete,
		sessiondata.ErrSessionCreateDirInvalid,
		sessiondata.ErrToolPartTooOld,
		sessiondata.ErrModelRouteUnknown,
		sessiondata.ErrRequestRefused,
		sessiondata.ErrSessionModelUnavailable,
		sessiondata.ErrPendingPromptRejected,
		ErrForeignCursor,
	}},
	{sessiondata.FailureNotFound, []error{
		sessiondata.ErrActionSessionMissing,
		sessiondata.ErrForkSourceMissing,
		sessiondata.ErrCompactionSummaryNotFound,
		sessiondata.ErrToolPartNotFound,
		sessiondata.ErrPromptSessionNotFound,
		sessiondata.ErrPendingPromptNotFound,
		sessiondata.ErrQuestionNotFound,
		sessiondata.ErrSessionControlSessionNotFound,
		sessiondata.ErrSubscriptionNotFound,
		sessiondata.ErrGoalNotLive,
		ErrUnknownSource,
	}},
	{sessiondata.FailureConflict, []error{
		sessiondata.ErrSessionActive,
		sessiondata.ErrApprovalNotOpen,
		sessiondata.ErrQuestionNotOpen,
		sessiondata.ErrOwnerManaged,
		sessiondata.ErrOwnerShared,
		sessiondata.ErrOwnerDaemonHosted,
		sessiondata.ErrOwnerElsewhere,
		sessiondata.ErrPromptOwnerElsewhere,
		sessiondata.ErrPromptSessionBusy,
		sessiondata.ErrPendingPromptUnavailable,
		sessiondata.ErrSessionControlNotRunning,
		sessiondata.ErrSessionControlNotPaused,
		sessiondata.ErrGoalStale,
		sessiondata.ErrForkChildElsewhere,
		sessiondata.ErrModelProviderFixed,
		sessiondata.ErrModelProviderNotConfigured,
	}},
	{sessiondata.FailureUnsupported, []error{
		sessiondata.ErrArchiveUnavailable,
		sessiondata.ErrEditUnavailable,
		sessiondata.ErrInjectUnavailable,
		sessiondata.ErrCompactUnavailable,
		sessiondata.ErrForkUnavailable,
		sessiondata.ErrForkCwdNotHonored,
		sessiondata.ErrGoalUnsupported,
		sessiondata.ErrLLMProxyUnsupported,
		sessiondata.ErrApprovalUnsupportedDecision,
		sessiondata.ErrPromptMediaUnsupported,
		ErrUnsupportedRunner,
	}},
	{sessiondata.FailureUnavailable, []error{
		sessiondata.ErrModelUnavailable,
		sessiondata.ErrPermissionUnavailable,
		sessiondata.ErrOwnerUnavailable,
		sessiondata.ErrPromptServiceUnavailable,
		sessiondata.ErrSessionControlUnavailable,
		sessiondata.ErrSessionCreateUnavailable,
		sessiondata.ErrCompactionSummaryUnavailable,
		sessiondata.ErrEventSourceUnavailable,
		sessiondata.ErrLLMProxyNotConfigured,
		sessiondata.ErrTUIUnavailable,
	}},
}
