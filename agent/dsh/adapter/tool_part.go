package adapter

import (
	"context"
	"errors"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiontranscript"
)

// ToolPart reads one tool call in full and maps the runner's own detail onto
// the neutral DTOs.
func (a *Adapter) ToolPart(ctx context.Context, sessionID string, seq int64, limit int64) (sessiontranscript.ToolPart, error) {
	if err := ctx.Err(); err != nil {
		return sessiontranscript.ToolPart{}, err
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiontranscript.ToolPart{}, err
	}
	if limit <= 0 {
		limit = sessiontranscript.ToolPartDefaultCap
	}
	if limit > sessiontranscript.ToolPartMaxCap {
		limit = sessiontranscript.ToolPartMaxCap
	}
	part, err := store.ToolPart(sessionID, seq, limit)
	if err != nil {
		switch {
		case errors.Is(err, dshsessions.ErrToolCallNotFound):
			return sessiontranscript.ToolPart{}, sessiontranscript.ErrToolPartNotFound
		case errors.Is(err, dshsessions.ErrToolCallTooOld):
			return sessiontranscript.ToolPart{}, sessiontranscript.ErrToolPartTooOld
		}
		return sessiontranscript.ToolPart{}, err
	}
	out := sessiontranscript.ToolPart{
		CallID: part.CallID, Tool: part.Tool, State: part.State,
		StartedAt: part.StartedAt, SettledAt: part.SettledAt,
		Args:   sessiontranscript.ToolPartText{Text: part.Args.Text, Bytes: part.Args.Bytes, Lines: part.Args.Lines, Truncated: part.Args.Truncated},
		Result: sessiontranscript.ToolPartText{Text: part.Result.Text, Bytes: part.Result.Bytes, Lines: part.Result.Lines, Truncated: part.Result.Truncated},
	}
	if part.Image != nil {
		out.Image = &sessiontranscript.ToolImage{AttachmentID: part.Image.AttachmentID, MimeType: part.Image.MimeType, Bytes: part.Image.Bytes, Width: part.Image.Width, Height: part.Image.Height, Name: part.Image.Name}
	}
	return out, nil
}
