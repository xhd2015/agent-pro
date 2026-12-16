package adapter

import (
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiontranscript"
)

func convertTodos(in []dshsessions.Todo) []sessiontranscript.Todo {
	if len(in) == 0 {
		return nil
	}
	out := make([]sessiontranscript.Todo, len(in))
	for i, t := range in {
		out[i] = sessiontranscript.Todo{Content: t.Content, Status: t.Status}
	}
	return out
}

func convertRows(in []dshsessions.Message) []sessiontranscript.Message {
	if len(in) == 0 {
		return nil
	}
	out := make([]sessiontranscript.Message, len(in))
	for i := range in {
		out[i] = convertMessage(in[i])
	}
	return out
}

func convertMessage(m dshsessions.Message) sessiontranscript.Message {
	out := sessiontranscript.Message{
		Seq:         m.Seq,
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
	if m.Injection != nil {
		out.Injection = &sessiontranscript.Injection{Source: m.Injection.Source, Form: m.Injection.Form, Label: m.Injection.Label, Summary: m.Injection.Summary}
	}
	if m.Present != nil {
		files := make([]sessiontranscript.PresentFile, len(m.Present.Files))
		for i, f := range m.Present.Files {
			files[i] = sessiontranscript.PresentFile{Path: f.Path, Description: f.Description}
		}
		out.Present = &sessiontranscript.Present{Files: files}
	}
	if m.Ask != nil {
		ask := &sessiontranscript.Ask{CallID: m.Ask.CallID}
		ask.Questions = make([]sessiontranscript.AskQuestion, len(m.Ask.Questions))
		for i, q := range m.Ask.Questions {
			qq := sessiontranscript.AskQuestion{ID: q.ID, Question: q.Question, Header: q.Header, Detail: q.Detail, MultiSelect: q.MultiSelect}
			qq.Options = make([]sessiontranscript.AskOption, len(q.Options))
			for j, o := range q.Options {
				qq.Options[j] = sessiontranscript.AskOption{Label: o.Label, Description: o.Description}
			}
			ask.Questions[i] = qq
		}
		ask.Answers = make([]sessiontranscript.AskAnswer, len(m.Ask.Answers))
		for i, ans := range m.Ask.Answers {
			ask.Answers[i] = sessiontranscript.AskAnswer{ID: ans.ID, Selected: append([]string(nil), ans.Selected...), Custom: ans.Custom}
		}
		out.Ask = ask
	}
	if len(m.Images) > 0 {
		out.Images = make([]sessiontranscript.Image, len(m.Images))
		for i, im := range m.Images {
			out.Images[i] = sessiontranscript.Image{MimeType: im.MimeType, Index: im.Index, SHA256: im.SHA256}
		}
	}
	if len(m.WithdrawnSeqs) > 0 {
		out.WithdrawnSeqs = append([]int64(nil), m.WithdrawnSeqs...)
	}
	if m.ToolImage != nil {
		out.ToolImage = &sessiontranscript.ToolImage{AttachmentID: m.ToolImage.AttachmentID, MimeType: m.ToolImage.MimeType, Bytes: m.ToolImage.Bytes, Width: m.ToolImage.Width, Height: m.ToolImage.Height, Name: m.ToolImage.Name}
	}
	if m.Job != nil {
		out.Job = &sessiontranscript.Job{ID: m.Job.ID, Label: m.Job.Label, Kind: m.Job.Kind, StartedAt: m.Job.StartedAt, SettledAt: m.Job.SettledAt}
	}
	return out
}
