package sessionactivity

import (
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	groksessions "github.com/xhd2015/agent-pro/agent/grok/sessions"
)

// chatReader is the per-runner half of a reader for a runner whose history is a
// chat transcript rather than a folded event log.
//
// Grok and Codex answer the same three questions -- is the process alive, what
// was the last message, what does the session say about itself -- and the code
// that turns those into a phase and a transcript is identical. Keeping two copies
// of that code meant two places for ClassifyChat to be called differently.
type chatReader struct {
	Runner string
	// Live reports whether the runner's process is still working this session.
	Live func(home, sessionID string) (bool, error)
	// Last returns the newest message's kind and tool name.
	Last func(home, sessionID string) (kind, tool string, err error)
	// Info returns the session's workspace, title and last write.
	Info func(home, sessionID string) (workspace, title string, updatedAt int64)
	// Rows returns the whole transcript, in order.
	Rows func(home, sessionID string) ([]chatLine, error)
	// Route returns the provider, model and directory the session recorded about
	// itself. It is separate from Info because a runner may state one half in a
	// different row than the other, and the row needs both to be honest about
	// where it ran. Nil for a runner whose log keeps no such record.
	Route func(home, sessionID string) (provider, model, workspace string)
}

var grokChat = chatReader{
	Runner: RunnerGrok,
	Live: func(home, sessionID string) (bool, error) {
		st, err := groksessions.Status(home, sessionID, true, nil)
		if err != nil {
			return false, err
		}
		return st.State == "running", nil
	},
	Last: func(home, sessionID string) (string, string, error) {
		msgs, err := groksessions.Messages(home, sessionID, &groksessions.MessagesOpts{Limit: 1, LimitSet: true})
		if err != nil || msgs == nil || len(msgs.Messages) == 0 {
			return "", "", err
		}
		last := msgs.Messages[len(msgs.Messages)-1]
		return last.Kind, last.Tool, nil
	},
	Info: func(home, sessionID string) (string, string, int64) {
		info, err := groksessions.Info(home, sessionID)
		if err != nil || info == nil {
			return "", "", 0
		}
		var updated int64
		if !info.UpdatedAt.IsZero() {
			updated = info.UpdatedAt.UnixMilli()
		}
		return info.CWD, info.Title, updated
	},
	Rows: func(home, sessionID string) ([]chatLine, error) {
		msgs, err := groksessions.Messages(home, sessionID, &groksessions.MessagesOpts{Limit: 0, LimitSet: true})
		if err != nil || msgs == nil {
			return nil, err
		}
		out := make([]chatLine, 0, len(msgs.Messages))
		for _, m := range msgs.Messages {
			out = append(out, chatLine{Kind: m.Kind, Text: m.Text, Tool: m.Tool, Time: m.Timestamp.UnixMilli()})
		}
		return out, nil
	},
}

var codexChat = chatReader{
	Runner: RunnerCodex,
	Live: func(home, sessionID string) (bool, error) {
		st, err := codexsessions.Status(home, sessionID, true, nil)
		if err != nil {
			return false, err
		}
		return st.State == "running", nil
	},
	Last: func(home, sessionID string) (string, string, error) {
		msgs, err := codexsessions.Messages(home, sessionID, &codexsessions.MessagesOpts{Limit: 1, LimitSet: true})
		if err != nil || msgs == nil || len(msgs.Messages) == 0 {
			return "", "", err
		}
		last := msgs.Messages[len(msgs.Messages)-1]
		return last.Kind, last.Tool, nil
	},
	Info: func(home, sessionID string) (string, string, int64) {
		info, err := codexsessions.Info(home, sessionID, 0)
		if err != nil || info == nil {
			return "", "", 0
		}
		var updated int64
		if !info.StartedAt.IsZero() {
			updated = info.StartedAt.UnixMilli()
		}
		return info.CWD, info.Title, updated
	},
	Route: func(home, sessionID string) (provider, model, workspace string) {
		msgs, err := codexsessions.Messages(home, sessionID, &codexsessions.MessagesOpts{Limit: 0, LimitSet: true})
		if err != nil || msgs == nil {
			return "", "", ""
		}
		return msgs.Provider, msgs.Model, msgs.CWD
	},
	Rows: func(home, sessionID string) ([]chatLine, error) {
		msgs, err := codexsessions.Messages(home, sessionID, &codexsessions.MessagesOpts{Limit: 0, LimitSet: true})
		if err != nil || msgs == nil {
			return nil, err
		}
		out := make([]chatLine, 0, len(msgs.Messages))
		for _, m := range msgs.Messages {
			out = append(out, chatLine{Kind: m.Kind, Text: m.Text, Tool: m.Tool,
				Encrypted: m.Encrypted, Turns: m.Turns, Time: m.Timestamp.UnixMilli()})
		}
		return out, nil
	},
}

// readChat is the one chat-shaped reader: alive plus the last message decides the
// phase, and the session's own info fills the rest.
//
// The home is a parameter, not a lookup: a machine can hold two Grok or two Codex
// directories, and a reader that resolved its own would answer about the wrong
// tree for one of them.
func readChat(r chatReader, home, sessionID string) (Snapshot, error) {
	live, err := r.Live(home, sessionID)
	if err != nil {
		return Snapshot{}, err
	}
	lastKind, tool, err := r.Last(home, sessionID)
	if err != nil {
		return Snapshot{}, err
	}
	kind, detail := ClassifyChat(lastKind, tool, live)
	snap := Snapshot{
		Runner:    r.Runner,
		SessionID: sessionID,
		Kind:      kind,
		Detail:    detail,
		Live:      live,
	}
	if workspace, title, updated := r.Info(home, sessionID); workspace != "" || title != "" || updated != 0 {
		snap.Workspace = workspace
		snap.Title = title
		snap.UpdatedAt = updated
	}
	// The route is a second question with a second answer: a runner may record the
	// directory in its session header and the model per turn, so reading only the
	// header is why a row carried one and not the other.
	if r.Route != nil {
		if provider, model, workspace := r.Route(home, sessionID); provider != "" || model != "" || workspace != "" {
			snap.Provider = provider
			snap.Model = model
			if snap.Workspace == "" {
				snap.Workspace = workspace
			}
		}
	}
	return snap, nil
}

// followChat is readChat plus the transcript, for the same runner.
func followChat(r chatReader, home, sessionID string, afterSeq int64, tail int) (Snapshot, []dshsessions.TranscriptRow, error) {
	snap, err := readChat(r, home, sessionID)
	if err != nil {
		return Snapshot{}, nil, err
	}
	rows, err := r.Rows(home, sessionID)
	if err != nil {
		return snap, nil, err
	}
	return snap, chatTranscript(rows, afterSeq, tail), nil
}

func readGrok(home, sessionID string) (Snapshot, error) {
	return readChat(grokChat, home, sessionID)
}

func readCodex(home, sessionID string) (Snapshot, error) {
	return readChat(codexChat, home, sessionID)
}

func followGrok(home, sessionID string, afterSeq int64, tail int) (Snapshot, []dshsessions.TranscriptRow, error) {
	return followChat(grokChat, home, sessionID, afterSeq, tail)
}

func followCodex(home, sessionID string, afterSeq int64, tail int) (Snapshot, []dshsessions.TranscriptRow, error) {
	return followChat(codexChat, home, sessionID, afterSeq, tail)
}
