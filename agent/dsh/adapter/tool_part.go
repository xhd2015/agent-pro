package adapter

import (
	"context"
	"errors"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// ToolPart reads one tool call in full and maps the runner's own detail onto
// the neutral DTOs.
func (a *Adapter) ToolPart(ctx context.Context, sessionID string, row sessiondata.RowID, limit int64) (sessiondata.ToolPart, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.ToolPart{}, err
	}
	seq, ok := seqOfRow(row)
	if !ok {
		return sessiondata.ToolPart{}, sessiondata.ErrToolPartNotFound
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiondata.ToolPart{}, err
	}
	if limit <= 0 {
		limit = sessiondata.ToolPartDefaultCap
	}
	if limit > sessiondata.ToolPartMaxCap {
		limit = sessiondata.ToolPartMaxCap
	}
	part, err := store.ToolPart(sessionID, seq, limit)
	if err != nil {
		switch {
		case errors.Is(err, dshsessions.ErrToolCallNotFound):
			return sessiondata.ToolPart{}, sessiondata.ErrToolPartNotFound
		case errors.Is(err, dshsessions.ErrToolCallTooOld):
			return sessiondata.ToolPart{}, sessiondata.ErrToolPartTooOld
		}
		return sessiondata.ToolPart{}, err
	}
	out := sessiondata.ToolPart{
		CallID: part.CallID, Tool: part.Tool, State: part.State,
		StartedAt: part.StartedAt, SettledAt: part.SettledAt,
		Args:   sessiondata.ToolPartText{Text: part.Args.Text, Bytes: part.Args.Bytes, Lines: part.Args.Lines, Truncated: part.Args.Truncated},
		Result: sessiondata.ToolPartText{Text: part.Result.Text, Bytes: part.Result.Bytes, Lines: part.Result.Lines, Truncated: part.Result.Truncated},
	}
	if part.Image != nil {
		out.Image = &sessiondata.ToolImage{AttachmentID: part.Image.AttachmentID, MimeType: part.Image.MimeType, Bytes: part.Image.Bytes, Width: part.Image.Width, Height: part.Image.Height, Name: part.Image.Name}
	}
	return out, nil
}

// seqOfRow reads a DSH row's identity back into its event sequence.
//
// The ordinal a multi-row event's id carries is dropped on purpose: a tool call
// is the only row its event produces, so the sequence is the whole address. It
// is `rowSeq` that reads the id, so this adapter has one reading of its own
// spelling rather than several.
func seqOfRow(row sessiondata.RowID) (int64, bool) {
	return rowSeq(row)
}
