package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type hostControlResult struct {
	subtype  string
	response map[string]any
	error    string
}

type pendingControl struct {
	requestID string
	subtype   string
	toolName  string
	callID    string
	input     map[string]any
	question  *sessiondata.Question
	approval  *sessiondata.Approval
}

func (a *Adapter) liveFor(sessionID string) *liveSession {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[strings.TrimSpace(sessionID)]
}

func (s *liveSession) allocControlID() string {
	return "claude-ctl-" + newUUID()
}

// sendHostControl sends one host->CLI control request and waits for its
// matching control_response.
func (s *liveSession) sendHostControl(ctx context.Context, subtype string, fields map[string]any) (map[string]any, error) {
	requestID := s.allocControlID()
	request := map[string]any{"subtype": subtype}
	for k, v := range fields {
		request[k] = v
	}
	line, err := json.Marshal(map[string]any{
		"type":       "control_request",
		"request_id": requestID,
		"request":    request,
	})
	if err != nil {
		return nil, err
	}
	wait := make(chan hostControlResult, 1)
	s.controlMu.Lock()
	s.waiters[requestID] = wait
	s.controlMu.Unlock()
	if err := s.writeLine(string(line)); err != nil {
		s.controlMu.Lock()
		delete(s.waiters, requestID)
		s.controlMu.Unlock()
		return nil, err
	}
	select {
	case <-ctx.Done():
		s.controlMu.Lock()
		delete(s.waiters, requestID)
		s.controlMu.Unlock()
		return nil, ctx.Err()
	case res := <-wait:
		if res.subtype == "error" {
			return nil, fmt.Errorf("%w: %s", sessiondata.ErrSessionControlUnavailable, res.error)
		}
		return res.response, nil
	}
}

func (s *liveSession) handleControlResponseLine(line []byte) {
	var raw struct {
		Response struct {
			Subtype   string         `json:"subtype"`
			RequestID string         `json:"request_id"`
			Response  map[string]any `json:"response"`
			Error     string         `json:"error"`
		} `json:"response"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return
	}
	s.controlMu.Lock()
	ch := s.waiters[raw.Response.RequestID]
	delete(s.waiters, raw.Response.RequestID)
	s.controlMu.Unlock()
	if ch == nil {
		return
	}
	ch <- hostControlResult{subtype: raw.Response.Subtype, response: raw.Response.Response, error: raw.Response.Error}
}

func (s *liveSession) sendControlResponse(requestID string, response map[string]any) error {
	line, err := json.Marshal(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": requestID,
			"response":   response,
		},
	})
	if err != nil {
		return err
	}
	return s.writeLine(string(line))
}

func (s *liveSession) handleControlRequest(line []byte) {
	var raw struct {
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype                 string          `json:"subtype"`
			ToolName                string          `json:"tool_name"`
			ToolUseID               string          `json:"tool_use_id"`
			Description             string          `json:"description"`
			RequiresUserInteraction bool            `json:"requires_user_interaction"`
			Input                   json.RawMessage `json:"input"`
		} `json:"request"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return
	}
	if raw.Request.Subtype != "can_use_tool" {
		_ = s.sendControlResponse(raw.RequestID, map[string]any{"subtype": "error", "error": "unsupported control request"})
		return
	}
	input := map[string]any{}
	if len(raw.Request.Input) > 0 {
		_ = json.Unmarshal(raw.Request.Input, &input)
	}
	callID := strings.TrimSpace(raw.Request.ToolUseID)
	if callID == "" {
		callID = raw.RequestID
	}
	pc := &pendingControl{
		requestID: raw.RequestID,
		subtype:   raw.Request.Subtype,
		toolName:  raw.Request.ToolName,
		callID:    callID,
		input:     input,
	}
	if raw.Request.ToolName == "AskUserQuestion" || raw.Request.RequiresUserInteraction {
		q := buildNeutralQuestion(callID, input)
		pc.question = &q
	} else {
		ap := buildNeutralApproval(raw.RequestID, callID, raw.Request.ToolName, raw.Request.Description, input)
		pc.approval = &ap
	}
	s.controlMu.Lock()
	s.controls[raw.RequestID] = pc
	s.pending.Add(1)
	s.controlMu.Unlock()
}

func buildNeutralQuestion(callID string, input map[string]any) sessiondata.Question {
	q := sessiondata.Question{CallID: callID, State: sessiondata.QuestionOpen}
	items, _ := input["questions"].([]any)
	for _, raw := range items {
		m, _ := raw.(map[string]any)
		if m == nil {
			continue
		}
		text, _ := m["question"].(string)
		header, _ := m["header"].(string)
		multi, _ := m["multiSelect"].(bool)
		aq := sessiondata.AskQuestion{ID: text, Question: text, Header: header, MultiSelect: multi}
		if opts, ok := m["options"].([]any); ok {
			for _, opt := range opts {
				om, _ := opt.(map[string]any)
				if om == nil {
					continue
				}
				label, _ := om["label"].(string)
				desc, _ := om["description"].(string)
				aq.Options = append(aq.Options, sessiondata.AskOption{Label: label, Description: desc})
			}
		}
		q.Questions = append(q.Questions, aq)
	}
	return q
}

func buildNeutralApproval(requestID, callID, toolName, description string, input map[string]any) sessiondata.Approval {
	cmd := ""
	if v, ok := input["command"].(string); ok {
		cmd = v
	}
	return sessiondata.Approval{
		ID:        requestID,
		CallID:    callID,
		ToolName:  toolName,
		Reason:    description,
		Command:   cmd,
		State:     sessiondata.ApprovalOpen,
		Decisions: sessiondata.DefaultDecisions(),
	}
}

func (a *Adapter) Questions(ctx context.Context, sessionID string) ([]sessiondata.Question, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := a.liveFor(sessionID)
	if s == nil {
		return []sessiondata.Question{}, nil
	}
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	out := []sessiondata.Question{}
	for _, pc := range s.controls {
		if pc.question != nil {
			out = append(out, *pc.question)
		}
	}
	return out, nil
}

func findPendingQuestion(s *liveSession, callID string) *pendingControl {
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	for _, pc := range s.controls {
		if pc.question != nil && pc.question.CallID == callID {
			return pc
		}
	}
	return nil
}

func findPendingApproval(s *liveSession, approvalID string) *pendingControl {
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	for _, pc := range s.controls {
		if pc.approval != nil && pc.approval.ID == approvalID {
			return pc
		}
	}
	return nil
}

func (a *Adapter) AnswerQuestion(ctx context.Context, sessionID, callID string, answers []sessiondata.AskAnswer) (sessiondata.QuestionOutcome, error) {
	s := a.liveFor(sessionID)
	if s == nil {
		return sessiondata.QuestionOutcome{Kind: sessiondata.QuestionOutcomeUnconfirmed}, fmt.Errorf("%w: %s", sessiondata.ErrQuestionNotFound, callID)
	}
	pc := findPendingQuestion(s, callID)
	if pc == nil || pc.question == nil {
		return sessiondata.QuestionOutcome{Kind: sessiondata.QuestionOutcomeUnconfirmed}, fmt.Errorf("%w: %s", sessiondata.ErrQuestionNotFound, callID)
	}
	if !pc.question.State.Answerable() {
		return sessiondata.QuestionOutcome{Kind: sessiondata.QuestionOutcomeUnconfirmed, Question: *pc.question}, &sessiondata.QuestionNotOpenError{State: pc.question.State, Answers: pc.question.Answers}
	}
	byID := map[string]sessiondata.AskQuestion{}
	for _, q := range pc.question.Questions {
		byID[q.ID] = q
	}
	answerMap := map[string]string{}
	for _, ans := range answers {
		q, ok := byID[ans.ID]
		if !ok {
			q = byID[ans.ID]
		}
		if !ok {
			continue
		}
		key := q.Question
		if key == "" {
			key = q.ID
		}
		value := strings.Join(ans.Selected, ", ")
		if value == "" {
			value = ans.Custom
		}
		if value == "" {
			value = "(skipped)"
		}
		answerMap[key] = value
	}
	updated := map[string]any{}
	for k, v := range pc.input {
		updated[k] = v
	}
	updated["answers"] = answerMap
	pc.question.Answers = append([]sessiondata.AskAnswer(nil), answers...)
	pc.question.State = sessiondata.QuestionSettled
	err := s.sendControlResponse(pc.requestID, map[string]any{
		"behavior":     "allow",
		"updatedInput": updated,
	})
	if err != nil {
		return sessiondata.QuestionOutcome{Kind: sessiondata.QuestionOutcomeUnconfirmed, Question: *pc.question}, err
	}
	s.controlMu.Lock()
	delete(s.controls, pc.requestID)
	s.pending.Add(-1)
	s.controlMu.Unlock()
	return sessiondata.QuestionOutcome{Kind: sessiondata.QuestionOutcomeConfirmed, Question: *pc.question}, nil
}

func (a *Adapter) Approvals(ctx context.Context, sessionID string) ([]sessiondata.Approval, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := a.liveFor(sessionID)
	if s == nil {
		return []sessiondata.Approval{}, nil
	}
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	out := []sessiondata.Approval{}
	for _, pc := range s.controls {
		if pc.approval != nil {
			out = append(out, *pc.approval)
		}
	}
	return out, nil
}

func (a *Adapter) AnswerApproval(ctx context.Context, sessionID, approvalID string, decision sessiondata.ApprovalDecision) (sessiondata.Approval, error) {
	s := a.liveFor(sessionID)
	if s == nil {
		return sessiondata.Approval{}, sessiondata.ErrApprovalNotOpen
	}
	pc := findPendingApproval(s, approvalID)
	if pc == nil || pc.approval == nil || !pc.approval.State.Answerable() {
		return sessiondata.Approval{}, sessiondata.ErrApprovalNotOpen
	}
	allow := false
	switch decision.Outcome {
	case sessiondata.ApprovalAllowedOnce, sessiondata.ApprovalAllowedForSession, sessiondata.ApprovalAllowedAndRemember:
		allow = true
	case sessiondata.ApprovalRejected:
		allow = false
	default:
		return sessiondata.Approval{}, sessiondata.ErrApprovalUnsupportedDecision
	}
	response := map[string]any{"behavior": "allow", "updatedInput": pc.input}
	if !allow {
		response = map[string]any{"behavior": "deny", "message": "denied by user"}
	}
	if err := s.sendControlResponse(pc.requestID, response); err != nil {
		return sessiondata.Approval{}, err
	}
	pc.approval.Outcome = decision.Outcome
	pc.approval.State = sessiondata.ApprovalDecided
	s.controlMu.Lock()
	delete(s.controls, pc.requestID)
	s.pending.Add(-1)
	s.controlMu.Unlock()
	return *pc.approval, nil
}

var claudePermissionModes = []sessiondata.PermissionOption{
	{Value: "default", Name: "Default", Description: "Use Claude Code's default permission handling"},
	{Value: "acceptEdits", Name: "Accept edits", Description: "Accept file edits automatically"},
	{Value: "auto", Name: "Auto", Description: "Let Claude decide whether to ask"},
	{Value: "bypassPermissions", Name: "Bypass", Description: "Run tools without prompting"},
	{Value: "manual", Name: "Manual", Description: "Ask for approval"},
	{Value: "dontAsk", Name: "Do not ask", Description: "Do not ask for approval"},
	{Value: "plan", Name: "Plan", Description: "Plan before edits"},
}

func (a *Adapter) Permission(ctx context.Context, sessionID string) (sessiondata.PermissionRead, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PermissionRead{}, err
	}
	current := ""
	if s := a.liveFor(sessionID); s != nil {
		current = s.permissionMode
	}
	if current == "" {
		if path, found := claudesessions.TranscriptPath(a.home, sessionID); found {
			if scan, err := claudesessions.Scan(path); err == nil {
				current = strings.TrimSpace(scan.Meta.PermissionMode)
			}
		}
	}
	if current == "" {
		if lease := a.leaseOf(sessionID); lease != nil {
			current = strings.TrimSpace(lease.PermissionMode)
		}
	}
	if current == "" {
		current = a.defaultPermissionMode()
	}
	if m := a.selectedPermission(sessionID); m != "" {
		current = m
	}
	return sessiondata.PermissionRead{
		Facts: sessiondata.PermissionFacts{
			Current:  current,
			Recorded: true,
			Options:  append([]sessiondata.PermissionOption(nil), claudePermissionModes...),
		},
	}, nil
}

// SupportedPermission declares Claude Code's permission capability. The live
// set_permission_mode host control request is accepted while a turn runs and
// applies immediately to the running turn's remaining tool calls (verified on
// Claude Code 2.1.358).
func (a *Adapter) SupportedPermission() sessionadapter.PermissionCapabilities {
	return sessionadapter.PermissionCapabilities{
		Read:         true,
		Write:        true,
		WhileRunning: sessiondata.PermissionChangeImmediate,
		// The default a new session starts in is the user's
		// `permissions.defaultMode`: readable, and writable in user settings.
		DefaultRead:  true,
		DefaultWrite: true,
	}
}

// SetPermission applies one of Claude's permission modes. On a live session it
// sends the set_permission_mode host control request, which Claude accepts
// while a turn is running: the running turn's remaining tool calls use the new
// mode. A session with no live process answers ErrPermissionUnavailable.
func (a *Adapter) SetPermission(ctx context.Context, sessionID, preset string, opts sessiondata.PermissionOptions) (string, error) {
	preset = strings.TrimSpace(preset)
	valid := false
	for _, o := range claudePermissionModes {
		if o.Value == preset {
			valid = true
			break
		}
	}
	if !valid {
		return "", sessiondata.ErrPermissionPresetUnknown
	}
	s := a.liveFor(sessionID)
	if s == nil {
		return "", sessiondata.ErrPermissionUnavailable
	}
	if _, err := s.sendHostControl(ctx, "set_permission_mode", map[string]any{"mode": preset}); err != nil {
		return "", err
	}
	s.mu.Lock()
	s.permissionMode = preset
	s.mu.Unlock()
	a.mu.Lock()
	if a.sessionPermissions == nil {
		a.sessionPermissions = map[string]string{}
	}
	a.sessionPermissions[strings.TrimSpace(sessionID)] = preset
	a.mu.Unlock()
	if a.settings != nil {
		a.settings.set(sessionID, func(s *sessionSetting) { s.Permission = preset })
	}
	return preset, nil
}

func (a *Adapter) SetModel(ctx context.Context, sessionID string, route sessiondata.ModelSelection, opts sessiondata.ModelOptions) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("claude session id is required: %w", sessiondata.ErrPromptSessionNotFound)
	}
	model := strings.TrimSpace(route.Model)
	if model == "" {
		return fmt.Errorf("claude model selection is empty")
	}
	if s := a.liveFor(sessionID); s != nil {
		if _, err := s.sendHostControl(ctx, "set_model", map[string]any{"model": model}); err != nil {
			return err
		}
		s.mu.Lock()
		s.model = model
		s.mu.Unlock()
	}
	a.mu.Lock()
	if a.sessionModels == nil {
		a.sessionModels = map[string]string{}
	}
	a.sessionModels[sessionID] = model
	a.mu.Unlock()
	if a.settings != nil {
		a.settings.set(sessionID, func(s *sessionSetting) { s.Model = model })
	}
	return nil
}

func (a *Adapter) SessionModel(ctx context.Context, sessionID string) (sessiondata.SessionModelRoutes, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionModelRoutes{}, err
	}
	var routes sessiondata.SessionModelRoutes
	a.mu.Lock()
	selected := a.sessionModels[sessionID]
	a.mu.Unlock()
	if selected == "" && a.settings != nil {
		selected = a.settings.get(sessionID).Model
	}
	if selected == "" {
		selected = a.modelFromTranscriptCommand(sessionID)
	}
	if selected != "" {
		routes.Next = &sessiondata.ModelSelection{Model: selected}
	}
	if path, found := claudesessions.TranscriptPath(a.home, sessionID); found {
		if scan, err := claudesessions.Scan(path); err == nil && strings.TrimSpace(scan.Meta.Model) != "" {
			routes.LastUsed = &sessiondata.ModelSelection{Model: strings.TrimSpace(scan.Meta.Model)}
		}
	}
	if routes.Next == nil && routes.LastUsed != nil {
		routes.Next = routes.LastUsed
	}
	return routes, nil
}

func (a *Adapter) SupportedControlActions() []sessiondata.SessionControlAction {
	return []sessiondata.SessionControlAction{sessiondata.SessionControlCancel}
}

func (a *Adapter) ControlSession(ctx context.Context, sessionID string, action sessiondata.SessionControlAction) error {
	switch action {
	case sessiondata.SessionControlCancel:
		s := a.liveFor(sessionID)
		if s == nil || s.activeTurn() == nil {
			return sessiondata.ErrSessionControlNotRunning
		}
		s.activeTurn().markInterrupted()
		if _, err := s.sendHostControl(ctx, "interrupt", map[string]any{}); err != nil {
			return err
		}
		return nil
	case sessiondata.SessionControlPause, sessiondata.SessionControlContinue:
		return sessiondata.ErrSessionControlUnavailable
	default:
		return sessiondata.ErrSessionControlUnavailable
	}
}
