package adapter

import (
	"context"
	"fmt"
	"sync"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiontranscript"
)

const (
	warmRows = 20
	warmScan = 400
)

type storeCache struct {
	mu     sync.Mutex
	stores map[string]*dshsessions.Store
}

func (s *storeCache) open(home string) (*dshsessions.Store, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stores == nil {
		s.stores = map[string]*dshsessions.Store{}
	}
	if store, ok := s.stores[home]; ok {
		return store, nil
	}
	store, err := dshsessions.NewStore(dshsessions.Options{Home: home})
	if err != nil {
		return nil, err
	}
	s.stores[home] = store
	return store, nil
}

// Transcript answers one bounded transcript window from the DSH store and maps
// the runner's own rows onto the neutral DTOs.
func (a *Adapter) Transcript(ctx context.Context, sessionID string, q sessiontranscript.Query) (sessiontranscript.Page, error) {
	if err := ctx.Err(); err != nil {
		return sessiontranscript.Page{}, err
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiontranscript.Page{}, err
	}
	tail := q.Tail
	if tail <= 0 {
		tail = 50
	}
	if q.Opening {
		view, err := store.ViewTailBefore(sessionID, 0, warmScan, nil)
		if err != nil {
			return sessiontranscript.Page{}, err
		}
		page := pageOf(view)
		rows := convertRows(view.Rows)
		page.Rows, page.Omitted, page.HasMore, page.AfterSeq = shapeOpening(rows, view.Truncated)
		page.Truncated = view.Truncated
		page.Revision = revisionOf(store, sessionID)
		return page, nil
	}
	var eligible func(dshsessions.Message) bool
	if !q.IncludeTools {
		eligible = func(m dshsessions.Message) bool { return m.Kind != dshsessions.TranscriptTool }
	}
	view, err := store.ViewTailBefore(sessionID, q.BeforeSeq, tail, eligible)
	if err != nil {
		return sessiontranscript.Page{}, err
	}
	page := pageOf(view)
	rows := convertRows(view.Rows)
	page.Rows = rows
	page.HasMore = len(rows) > tail || view.Truncated
	for _, m := range rows {
		if m.Seq > page.AfterSeq {
			page.AfterSeq = m.Seq
		}
	}
	if q.BeforeSeq == 0 && page.AfterSeq < q.AfterSeq {
		page.AfterSeq = q.AfterSeq
	}
	page.Truncated = view.Truncated
	page.Revision = revisionOf(store, sessionID)
	return page, nil
}

func pageOf(view *dshsessions.View) sessiontranscript.Page {
	if view == nil {
		return sessiontranscript.Page{}
	}
	return sessiontranscript.Page{
		Provider: view.Provider, Model: view.Model, ReasoningEffort: view.ReasoningEffort,
		Title: view.Title, UpdatedAt: view.UpdatedAt, Todos: convertTodos(view.Todos),
	}
}

func shapeOpening(rows []sessiontranscript.Message, truncated bool) ([]sessiontranscript.Message, *sessiontranscript.Gap, bool, int64) {
	recentAt := 0
	if len(rows) > warmRows {
		recentAt = len(rows) - warmRows
	}
	recent := append([]sessiontranscript.Message(nil), rows[recentAt:]...)
	out := recent
	hasMore := truncated
	var gap *sessiontranscript.Gap
	user := -1
	for i := recentAt - 1; i >= 0; i-- {
		if rows[i].Kind == "user" {
			user = i
			break
		}
	}
	if user >= 0 {
		out = append([]sessiontranscript.Message{rows[user]}, recent...)
		hasMore = truncated || user > 0
		if omitted := rows[user+1 : recentAt]; len(omitted) > 0 {
			gap = &sessiontranscript.Gap{FromSeq: rows[user].Seq + 1, ToSeq: recent[0].Seq - 1, Count: len(omitted)}
		}
	}
	var afterSeq int64
	for _, m := range out {
		if m.Seq > afterSeq {
			afterSeq = m.Seq
		}
	}
	return out, gap, hasMore, afterSeq
}

func revisionOf(store *dshsessions.Store, sessionID string) string {
	if rev, ok := store.Revision(sessionID); ok {
		return rev
	}
	return ""
}

// TranscriptRevision answers the artifact identity a warm window is checked
// against, without decoding a row.
func (a *Adapter) TranscriptRevision(sessionID string) (string, error) {
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return "", err
	}
	if rev, ok := store.Revision(sessionID); ok {
		return rev, nil
	}
	return "", fmt.Errorf("transcript revision unavailable for %s", sessionID)
}
