package adapter

import (
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func convertTodos(in []dshsessions.Todo) []sessiondata.Todo {
	if len(in) == 0 {
		return nil
	}
	out := make([]sessiondata.Todo, len(in))
	for i, t := range in {
		out[i] = sessiondata.Todo{Content: t.Content, Status: t.Status}
	}
	return out
}

func convertRows(in []dshsessions.Message) []sessiondata.Message {
	if len(in) == 0 {
		return nil
	}
	out := make([]sessiondata.Message, len(in))
	for i := range in {
		out[i] = convertMessage(in[i])
	}
	return out
}

func convertMessage(m dshsessions.Message) sessiondata.Message {
	out := sessiondata.Message{
		ID:          rowID(m.Seq, m.Ord),
		Seq:         m.Seq,
		Anchor:      string(SeqAnchor(m.Seq)),
		Time:        m.Time,
		Kind:        m.Kind,
		Text:        m.Text,
		Sum:         m.Sum,
		Tool:        m.Tool,
		Ref:         m.Ref,
		RequestID:   m.RequestID,
		ResumedAt:   m.ResumedAt,
		Withdrawn:   m.Withdrawn,
		Encrypted:   m.Encrypted,
		Turns:       m.Turns,
		Pending:     m.Pending,
		Error:       m.Error,
		Interrupted: m.Interrupted,
		DurationMs:  m.DurationMs,
		FilePath:    m.FilePath,
	}
	if m.CompactionID != "" || m.SourceCommandID != "" {
		out.Compaction = &sessiondata.CompactionAddress{
			CompactionID:    sessiondata.CompactionID(m.CompactionID),
			SourceCommandID: sessiondata.SourceCommandID(m.SourceCommandID),
		}
	}
	if m.Injection != nil {
		out.Injection = &sessiondata.Injection{Source: m.Injection.Source, Form: m.Injection.Form, Label: m.Injection.Label, Summary: m.Injection.Summary}
	}
	if m.Present != nil {
		files := make([]sessiondata.PresentFile, len(m.Present.Files))
		for i, f := range m.Present.Files {
			files[i] = sessiondata.PresentFile{Path: f.Path, Description: f.Description}
		}
		out.Present = &sessiondata.Present{Files: files}
	}
	if m.Retry != nil {
		out.Retry = convertRetry(m.Retry)
	}
	if m.Ask != nil {
		ask := &sessiondata.Ask{CallID: m.Ask.CallID}
		ask.Questions = make([]sessiondata.AskQuestion, len(m.Ask.Questions))
		for i, q := range m.Ask.Questions {
			qq := sessiondata.AskQuestion{ID: q.ID, Question: q.Question, Header: q.Header, Detail: q.Detail, MultiSelect: q.MultiSelect}
			qq.Options = make([]sessiondata.AskOption, len(q.Options))
			for j, o := range q.Options {
				qq.Options[j] = sessiondata.AskOption{Label: o.Label, Description: o.Description}
			}
			ask.Questions[i] = qq
		}
		ask.Answers = make([]sessiondata.AskAnswer, len(m.Ask.Answers))
		for i, ans := range m.Ask.Answers {
			ask.Answers[i] = sessiondata.AskAnswer{ID: ans.ID, Selected: append([]string(nil), ans.Selected...), Custom: ans.Custom}
		}
		out.Ask = ask
	}
	if len(m.Images) > 0 {
		out.Images = make([]sessiondata.Image, len(m.Images))
		for i, im := range m.Images {
			out.Images[i] = sessiondata.Image{MimeType: im.MimeType, Index: im.Index, SHA256: im.SHA256}
		}
	}
	if len(m.WithdrawnSeqs) > 0 {
		out.WithdrawnSeqs = append([]int64(nil), m.WithdrawnSeqs...)
	}
	if m.ToolImage != nil {
		out.ToolImage = &sessiondata.ToolImage{AttachmentID: m.ToolImage.AttachmentID, MimeType: m.ToolImage.MimeType, Bytes: m.ToolImage.Bytes, Width: m.ToolImage.Width, Height: m.ToolImage.Height, Name: m.ToolImage.Name}
	}
	if m.Job != nil {
		out.Job = &sessiondata.Job{ID: m.Job.ID, Label: m.Job.Label, Kind: m.Job.Kind, StartedAt: m.Job.StartedAt, SettledAt: m.Job.SettledAt}
	}
	switch {
	case m.Pending:
		out.Status = sessiondata.StatusInProgress
	case m.Error:
		out.Status = sessiondata.StatusFailed
	case m.Interrupted:
		out.Status = sessiondata.StatusInterrupted
	}
	return out
}

func convertRetry(in *dshsessions.Retry) *sessiondata.Retry {
	if in == nil {
		return nil
	}
	out := &sessiondata.Retry{
		Attempt:    in.Attempt,
		MaxRetries: in.MaxRetries,
		Mode:       in.Mode,
		DelayMs:    in.DelayMs,
		State:      in.State,
		StartedAt:  in.StartedAt,
	}
	if in.Failure != nil {
		out.Failure = &sessiondata.RetryFailure{
			Code:         in.Failure.Code,
			Message:      in.Failure.Message,
			ProviderCode: in.Failure.ProviderCode,
		}
	}
	return out
}
