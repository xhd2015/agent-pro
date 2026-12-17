package adapter

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Search searches the session's projected transcript rows through the neutral
// message DTOs.
func (a *Adapter) Search(ctx context.Context, sessionID string, q sessiondata.SearchQuery) (sessiondata.SearchResult, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SearchResult{}, err
	}
	if strings.TrimSpace(q.Pattern) == "" {
		return sessiondata.SearchResult{}, fmt.Errorf("search pattern is required")
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiondata.SearchResult{}, err
	}
	insp, err := store.Inspect(sessionID)
	if err != nil {
		return sessiondata.SearchResult{}, err
	}
	rows := convertRows(dshsessions.ProjectInspection(insp).Rows)
	turns := dshTurns(insp.Events)
	kinds := map[string]bool{}
	for _, k := range q.Kinds {
		k = strings.ToLower(strings.TrimSpace(k))
		if k != "" {
			kinds[k] = true
		}
	}
	if len(kinds) == 0 {
		kinds["user"] = true
		kinds["assistant"] = true
	}
	var re *regexp.Regexp
	if q.Regex {
		pattern := q.Pattern
		if q.IgnoreCase {
			pattern = "(?i)" + pattern
		}
		re, err = regexp.Compile(pattern)
		if err != nil {
			return sessiondata.SearchResult{}, fmt.Errorf("invalid search regex: %w", err)
		}
	}
	max := q.Max
	if max <= 0 {
		max = 50
	}
	hits := []sessiondata.SearchHit{}
	scanned := 0
	for _, row := range rows {
		scanned++
		if q.BeforeSeq > 0 && row.Seq >= q.BeforeSeq {
			continue
		}
		if q.AfterSeq > 0 && row.Seq <= q.AfterSeq {
			continue
		}
		if !kinds[strings.ToLower(strings.TrimSpace(row.Kind))] {
			continue
		}
		turn := turnForSeq(turns, row.Seq)
		if q.Turn > 0 && turn != q.Turn {
			continue
		}
		text := row.Text
		if text == "" {
			continue
		}
		start, end, ok := searchBounds(text, q.Pattern, q.IgnoreCase, re)
		if !ok {
			continue
		}
		if len(hits) >= max {
			return sessiondata.SearchResult{Hits: hits, HasMore: true, Scanned: scanned}, nil
		}
		hits = append(hits, sessiondata.SearchHit{
			Turn:    turn,
			Seq:     row.Seq,
			Time:    row.Time,
			Kind:    row.Kind,
			Snippet: searchSnippet(text, start, end),
		})
	}
	return sessiondata.SearchResult{Hits: hits, Scanned: scanned}, nil
}

func turnForSeq(turns []sessiondata.Turn, seq int64) int64 {
	for _, t := range turns {
		if seq < t.StartSeq {
			continue
		}
		if t.EndSeq > 0 && seq > t.EndSeq {
			continue
		}
		return t.Number
	}
	return 0
}

func searchBounds(text, pattern string, ignoreCase bool, re *regexp.Regexp) (int, int, bool) {
	if re != nil {
		loc := re.FindStringIndex(text)
		if loc == nil {
			return 0, 0, false
		}
		return loc[0], loc[1], true
	}
	hay := text
	needle := pattern
	if ignoreCase {
		hay = strings.ToLower(hay)
		needle = strings.ToLower(needle)
	}
	at := strings.Index(hay, needle)
	if at < 0 {
		return 0, 0, false
	}
	return at, at + len(needle), true
}

func searchSnippet(text string, start, end int) string {
	runes := []rune(text)
	rStart := utf8.RuneCountInString(text[:start])
	rEnd := utf8.RuneCountInString(text[:end])
	lo := rStart - 80
	if lo < 0 {
		lo = 0
	}
	hi := rEnd + 80
	if hi > len(runes) {
		hi = len(runes)
	}
	s := string(runes[lo:hi])
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}
