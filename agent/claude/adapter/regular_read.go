package adapter

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionstats"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

func (a *Adapter) transcriptPath(sessionID string) (string, bool) {
	return claudesessions.TranscriptPath(a.home, strings.TrimSpace(sessionID))
}

func readRawTranscript(path string) ([]map[string]any, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 256*1024), turnScanMaxLine)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err == nil {
			out = append(out, m)
		}
	}
	return out, sc.Err()
}

func (a *Adapter) Usage(ctx context.Context, sessionID string) (sessionusage.Snapshot, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return sessionusage.Snapshot{}, nil
	}
	rows, err := readRawTranscript(path)
	if err != nil {
		return sessionusage.Snapshot{}, err
	}
	var snap sessionusage.Snapshot
	for _, r := range rows {
		t, _ := r["type"].(string)
		if t != "assistant" {
			continue
		}
		msg, _ := r["message"].(map[string]any)
		usage, _ := msg["usage"].(map[string]any)
		if usage == nil {
			continue
		}
		in := number(usage["input_tokens"])
		out := number(usage["output_tokens"])
		cacheRead := number(usage["cache_read_input_tokens"])
		cacheCreate := number(usage["cache_creation_input_tokens"])
		snap.Tokens += in + out
		snap.CacheRead += cacheRead
		snap.BilledInput += in + cacheCreate + cacheRead
		if used := in + cacheRead + cacheCreate; used > snap.ContextUsed {
			snap.ContextUsed = used
		}
	}
	for _, r := range rows {
		if r["type"] == "user" {
			snap.Turns++
		}
	}
	return snap, nil
}

func number(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}

func (a *Adapter) Stats(ctx context.Context, sessionID string) (sessionstats.Record, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return sessionstats.Record{}, nil
	}
	rows, err := readRawTranscript(path)
	if err != nil {
		return sessionstats.Record{}, err
	}
	var rec sessionstats.Record
	turn := 0
	step := 0
	for _, r := range rows {
		switch r["type"] {
		case "user":
			turn++
		case "assistant":
			msg, _ := r["message"].(map[string]any)
			usage, _ := msg["usage"].(map[string]any)
			ts := parseTimeMs(r["timestamp"])
			step++
			rec.Steps = append(rec.Steps, sessionstats.Step{
				Turn:  turn,
				Step:  step,
				Start: ts,
				End:   ts,
			})
			if rec.From == 0 || ts < rec.From {
				rec.From = ts
			}
			if ts > rec.To {
				rec.To = ts
			}
			rec.PromptTokens += number(usage["input_tokens"]) + number(usage["cache_read_input_tokens"]) + number(usage["cache_creation_input_tokens"])
			rec.OutputTokens += number(usage["output_tokens"])
			rec.Turns = turn
		}
	}
	rec.Revision, _ = a.TranscriptRevision(sessionID)
	return rec, nil
}

func (a *Adapter) StatsRevision(sessionID string) (string, bool) {
	rev, err := a.TranscriptRevision(sessionID)
	return rev, err == nil
}

func parseTimeMs(v any) int64 {
	s, _ := v.(string)
	if s == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

func (a *Adapter) Turns(ctx context.Context, sessionID string, q sessiondata.TurnQuery) (sessiondata.TurnPage, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return sessiondata.TurnPage{}, nil
	}
	scan, err := claudesessions.Scan(path)
	if err != nil {
		return sessiondata.TurnPage{}, err
	}
	var turns []sessiondata.Turn
	var cur *sessiondata.Turn
	for _, row := range scan.Rows {
		switch row.Kind {
		case "user":
			if cur != nil {
				turns = append(turns, *cur)
			}
			cur = &sessiondata.Turn{ID: fmt.Sprintf("turn-%d", len(turns)+1), Ordinal: int64(len(turns) + 1), Status: "completed", StartedAt: row.Time}
		case "assistant":
			if cur == nil {
				cur = &sessiondata.Turn{ID: fmt.Sprintf("turn-%d", len(turns)+1), Ordinal: int64(len(turns) + 1), Status: "completed", StartedAt: row.Time}
			}
			if row.StopReason == "end_turn" || row.StopReason == "stop_sequence" {
				cur.Status = "completed"
				cur.Outcome = "completed"
				cur.EndedAt = row.Time
				if cur.DurationMs == 0 && row.Time > cur.StartedAt {
					cur.DurationMs = row.Time - cur.StartedAt
				}
			} else if row.StopReason != "" {
				cur.Status = "failed"
				cur.Outcome = "failed"
				cur.EndedAt = row.Time
			}
		}
	}
	if cur != nil {
		turns = append(turns, *cur)
	}
	if len(turns) == 0 {
		return sessiondata.TurnPage{}, nil
	}
	// newest first
	for i, j := 0, len(turns)-1; i < j; i, j = i+1, j-1 {
		turns[i], turns[j] = turns[j], turns[i]
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if len(turns) > limit {
		turns = turns[:limit]
	}
	return sessiondata.TurnPage{Turns: turns, HasMore: false}, nil
}

func (a *Adapter) UserRows(ctx context.Context, sessionID string) (*sessiondata.UserRowsFacts, bool, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return nil, false, nil
	}
	scan, err := claudesessions.Scan(path)
	if err != nil {
		return nil, true, err
	}
	facts := &sessiondata.UserRowsFacts{}
	seq := int64(0)
	for _, row := range scan.Rows {
		seq++
		if row.Kind != "user" {
			continue
		}
		facts.Rows = append(facts.Rows, sessiondata.UserRowFacts{Seq: seq, Text: row.Text, Time: row.Time})
	}
	facts.Total = int64(len(facts.Rows))
	if n := len(facts.Rows); n > 0 {
		facts.Last = facts.Rows[n-1].Seq
	}
	return facts, true, nil
}

func (a *Adapter) Facts(ctx context.Context, sessionID string) (sessiondata.SessionFacts, error) {
	meta, found, err := a.readMeta(sessionID)
	if err != nil {
		return sessiondata.SessionFacts{}, err
	}
	if !found {
		if lease := a.leaseOf(sessionID); lease != nil {
			return sessiondata.SessionFacts{SessionID: sessionID, HaveRecord: false, Title: "", WorkingDir: &sessiondata.WorkingDirFacts{Cwd: lease.Dir}, Model: &sessiondata.ModelFacts{LastUsed: &sessiondata.ModelRouteFacts{Model: lease.Model}}, QueueKnown: true}, nil
		}
		return sessiondata.SessionFacts{}, nil
	}
	f := sessiondata.SessionFacts{
		SessionID:    sessionID,
		Title:        meta.Title,
		HaveRecord:   true,
		CaughtUp:     true,
		Fresh:        true,
		ArtifactSize: meta.Size,
		ModifiedAt:   meta.ModTimeMs,
		LastEventAt:  meta.LastEventAt,
		Outcome:      &sessiondata.Outcome{Turns: meta.Turns, Last: meta.Outcome, Running: a.liveFor(sessionID) != nil && a.liveFor(sessionID).activeTurn() != nil},
		Round:        roundVerdictForOutcome(meta.Outcome),
		WorkingDir:   &sessiondata.WorkingDirFacts{Cwd: meta.Workspace},
		Model:        &sessiondata.ModelFacts{LastUsed: &sessiondata.ModelRouteFacts{Model: meta.Model}},
		QueueKnown:   true,
	}
	if q, err := a.Queue(ctx, sessionID); err == nil && q.Known {
		f.Queue = q.Items
	}
	if perm, err := a.Permission(ctx, sessionID); err == nil {
		f.Permission = &perm.Facts
	}
	return f, nil
}

func (a *Adapter) TranscriptRevision(sessionID string) (string, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return "missing", nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano()), nil
}

func (a *Adapter) Await(ctx context.Context, sessionID string, from sessiondata.Cursor) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	initialRows := -1
	if path, found := a.transcriptPath(sessionID); found {
		if scan, err := claudesessions.Scan(path); err == nil {
			initialRows = len(scan.Rows)
		}
	}
	if strings.HasPrefix(string(from), "r:") {
		if n, err := parseRowCursor(string(from)); err == nil && initialRows > n {
			return nil
		}
	}
	initialRev, _ := a.TranscriptRevision(sessionID)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if rev, _ := a.TranscriptRevision(sessionID); rev != initialRev {
				return nil
			}
		}
	}
}

func (a *Adapter) Delta(ctx context.Context, sessionID string, from sessiondata.Cursor, limit int, includeTools bool) (sessiondata.Delta, error) {
	if limit <= 0 {
		limit = transcriptDefaultLimit
	}
	page, err := a.Transcript(ctx, sessionID, sessiondata.Query{Cursor: from, Direction: sessiondata.Forward, Limit: limit, IncludeTools: includeTools})
	if err != nil {
		return sessiondata.Delta{}, err
	}
	return sessiondata.Delta{Rows: page.Rows, Window: page.Window, From: from}, nil
}

func (a *Adapter) Search(ctx context.Context, sessionID string, q sessiondata.SearchQuery) (sessiondata.SearchResult, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return sessiondata.SearchResult{}, nil
	}
	scan, err := claudesessions.Scan(path)
	if err != nil {
		return sessiondata.SearchResult{}, err
	}
	var re *regexp.Regexp
	if q.Regex {
		pat := q.Pattern
		if q.IgnoreCase {
			pat = "(?i)" + pat
		}
		if re, err = regexp.Compile(pat); err != nil {
			return sessiondata.SearchResult{}, err
		}
	}
	kinds := map[string]bool{}
	for _, k := range q.Kinds {
		kinds[k] = true
	}
	limit := q.Max
	if limit <= 0 {
		limit = 50
	}
	var out sessiondata.SearchResult
	seq := int64(0)
	for _, row := range scan.Rows {
		seq++
		if len(kinds) > 0 && !kinds[row.Kind] {
			continue
		}
		if q.BeforeSeq > 0 && seq >= q.BeforeSeq {
			continue
		}
		if q.AfterSeq > 0 && seq <= q.AfterSeq {
			continue
		}
		match := false
		if re != nil {
			match = re.MatchString(row.Text)
		} else if q.IgnoreCase {
			match = strings.Contains(strings.ToLower(row.Text), strings.ToLower(q.Pattern))
		} else {
			match = strings.Contains(row.Text, q.Pattern)
		}
		if !match {
			continue
		}
		out.Scanned++
		if len(out.Hits) >= limit {
			out.HasMore = true
			continue
		}
		out.Hits = append(out.Hits, sessiondata.SearchHit{Seq: seq, Time: row.Time, Kind: row.Kind, Snippet: row.Text})
	}
	return out, nil
}

func (a *Adapter) Describe(ctx context.Context, sessionID string) (sessiondata.SessionDescriptor, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return sessiondata.SessionDescriptor{}, fmt.Errorf("claude session %q has no transcript: %w", sessionID, sessiondata.ErrPromptSessionNotFound)
	}
	info, err := os.Stat(path)
	if err != nil {
		return sessiondata.SessionDescriptor{}, err
	}
	return sessiondata.SessionDescriptor{
		SessionDir:     filepath.Dir(path),
		EventsFile:     path,
		Format:         sessiondata.FormatJSONL,
		FormatVersion:  1,
		SizeBytes:      info.Size(),
		FileModifiedAt: info.ModTime().UnixMilli(),
	}, nil
}

func (a *Adapter) ToolPart(ctx context.Context, sessionID string, row sessiondata.RowID, limit int64) (sessiondata.ToolPart, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return sessiondata.ToolPart{}, sessiondata.ErrToolPartNotFound
	}
	rows, err := readRawTranscript(path)
	if err != nil {
		return sessiondata.ToolPart{}, err
	}
	rowID := string(row)
	var callID, tool string
	var args any
	var start int64
	for _, r := range rows {
		if r["type"] != "assistant" {
			continue
		}
		msg, _ := r["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		for _, block := range content {
			b, _ := block.(map[string]any)
			if b["type"] != "tool_use" {
				continue
			}
			id, _ := b["id"].(string)
			recID, _ := r["uuid"].(string)
			if id == rowID || recID == rowID || strings.HasPrefix(rowID, recID+"#") {
				callID = id
				tool, _ = b["name"].(string)
				args = b["input"]
				start = parseTimeMs(r["timestamp"])
				break
			}
		}
		if callID != "" {
			break
		}
	}
	if callID == "" {
		return sessiondata.ToolPart{}, sessiondata.ErrToolPartNotFound
	}
	tp := sessiondata.ToolPart{CallID: callID, Tool: tool, State: "pending", StartedAt: start}
	rawArgs, _ := json.Marshal(args)
	tp.Args = sessiondata.ToolPartText{Text: truncateText(string(rawArgs), limit)}
	for _, r := range rows {
		if r["type"] != "user" {
			continue
		}
		msg, _ := r["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		for _, block := range content {
			b, _ := block.(map[string]any)
			if b["type"] != "tool_result" {
				continue
			}
			id, _ := b["tool_use_id"].(string)
			if id != callID {
				continue
			}
			tp.State = "completed"
			if e, _ := b["is_error"].(bool); e {
				tp.State = "error"
			}
			tp.SettledAt = parseTimeMs(r["timestamp"])
			rawResult, _ := json.Marshal(b["content"])
			tp.Result = sessiondata.ToolPartText{Text: truncateText(string(rawResult), limit)}
			return tp, nil
		}
	}
	return tp, nil
}

func truncateText(s string, limit int64) string {
	if limit <= 0 {
		limit = sessiondata.ToolPartDefaultCap
	}
	if limit > sessiondata.ToolPartMaxCap {
		limit = sessiondata.ToolPartMaxCap
	}
	if int64(len(s)) <= limit {
		return s
	}
	return s[:limit]
}

func (a *Adapter) RowAt(sessionID string, row sessiondata.RowID) (sessiondata.Message, bool, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return sessiondata.Message{}, false, nil
	}
	scan, err := claudesessions.Scan(path)
	if err != nil {
		return sessiondata.Message{}, false, err
	}
	for i, r := range scan.Rows {
		if sessiondata.RowID(r.ID) == row {
			return a.messageOf(sessionID, r, int64(i+1)), true, nil
		}
	}
	return sessiondata.Message{}, false, nil
}

func (a *Adapter) Image(sessionID string, row sessiondata.RowID, index int) ([]byte, string, bool, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return nil, "", false, nil
	}
	rows, err := readRawTranscript(path)
	if err != nil {
		return nil, "", false, err
	}
	rowID := string(row)
	var rec map[string]any
	for _, r := range rows {
		uuid, _ := r["uuid"].(string)
		if uuid == rowID || strings.HasPrefix(rowID, uuid+"#") {
			rec = r
			break
		}
	}
	if rec == nil {
		return nil, "", false, nil
	}
	msg, _ := rec["message"].(map[string]any)
	content, _ := msg["content"].([]any)
	imgIdx := 0
	for _, block := range content {
		b, _ := block.(map[string]any)
		if b["type"] != "image" {
			continue
		}
		if imgIdx == index {
			src, _ := b["source"].(map[string]any)
			if src == nil || src["type"] != "base64" {
				return nil, "", false, nil
			}
			raw, _ := src["data"].(string)
			data, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				return nil, "", false, err
			}
			mime, _ := src["media_type"].(string)
			return data, mime, true, nil
		}
		imgIdx++
	}
	return nil, "", false, nil
}

func (a *Adapter) Attachment(digest string) (string, []byte, bool) {
	return "", nil, false
}

func (a *Adapter) Title(ctx context.Context, sessionID string) (string, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return "", nil
	}
	rows, err := readRawTranscript(path)
	if err != nil {
		return "", err
	}
	title := ""
	for _, r := range rows {
		switch r["type"] {
		case "custom-title":
			if v, _ := r["customTitle"].(string); strings.TrimSpace(v) != "" {
				title = strings.TrimSpace(v)
			}
		case "agent-name":
			if v, _ := r["agentName"].(string); strings.TrimSpace(v) != "" {
				title = strings.TrimSpace(v)
			}
		}
	}
	return title, nil
}

func (a *Adapter) Titles(ctx context.Context, sessionIDs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range sessionIDs {
		title, err := a.Title(ctx, id)
		if err != nil {
			return nil, err
		}
		out[id] = title
	}
	return out, nil
}

func (a *Adapter) SetTitle(ctx context.Context, sessionID, title string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("claude title is empty")
	}
	_, err := a.ExecuteCommand(ctx, sessionID, sessiondata.Command{Line: "/rename " + title})
	return err
}

func (a *Adapter) Queue(ctx context.Context, sessionID string) (sessiondata.QueueState, error) {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return sessiondata.QueueState{Known: true}, nil
	}
	rows, err := readRawTranscript(path)
	if err != nil {
		return sessiondata.QueueState{}, err
	}
	var items []sessiondata.QueueMessage
	next := 0
	for _, r := range rows {
		if r["type"] != "queue-operation" {
			continue
		}
		op, _ := r["operation"].(string)
		switch op {
		case "enqueue":
			next++
			text := ""
			switch c := r["content"].(type) {
			case string:
				text = c
			default:
				if c != nil {
					raw, _ := json.Marshal(c)
					text = string(raw)
				}
			}
			items = append(items, sessiondata.QueueMessage{ID: fmt.Sprintf("queue-%d", next), Index: len(items), Target: sessiondata.QueueTargetNextTurn, Text: text})
		case "dequeue":
			if len(items) > 0 {
				items = items[1:]
			}
		}
	}
	return sessiondata.QueueState{Known: true, Items: items}, nil
}

func (a *Adapter) ExecuteCommand(ctx context.Context, sessionID string, cmd sessiondata.Command) (sessiondata.CommandResult, error) {
	line := strings.TrimSpace(cmd.Line)
	if line == "" {
		return sessiondata.CommandResult{}, fmt.Errorf("%w: empty command", sessiondata.ErrCommandUnknown)
	}
	op := a.sessionOp(sessionID)
	op.Lock()
	defer op.Unlock()
	if err := a.waitForIdleTurn(ctx, sessionID); err != nil {
		return sessiondata.CommandResult{}, err
	}
	in, _, err := a.prepareTurn(sessionID, newUUID(), line, nil)
	if err != nil {
		return sessiondata.CommandResult{}, err
	}
	t, err := a.startTurn(ctx, in)
	if err != nil {
		return sessiondata.CommandResult{}, err
	}
	select {
	case <-ctx.Done():
		return sessiondata.CommandResult{}, ctx.Err()
	case <-t.done:
	}
	text, subtype, isErr, _ := t.resultSnapshot()
	kind := sessiondata.CommandSucceeded
	if isErr || (subtype != "" && subtype != "success") {
		kind = sessiondata.CommandFailed
	}
	return sessiondata.CommandResult{CommandID: t.messageUUID, Kind: kind, Text: text}, nil
}

func (a *Adapter) SupportsCommandModelSelection() bool { return false }

func (a *Adapter) CompactionSummary(ctx context.Context, sessionID string, address sessiondata.CompactionAddress) (sessiondata.CompactionSummary, error) {
	if address.Empty() {
		return sessiondata.CompactionSummary{}, fmt.Errorf("%w: empty compaction address", sessiondata.ErrCompactionSummaryNotFound)
	}
	path, found := a.transcriptPath(sessionID)
	if !found {
		return sessiondata.CompactionSummary{}, sessiondata.ErrCompactionSummaryNotFound
	}
	rows, err := readRawTranscript(path)
	if err != nil {
		return sessiondata.CompactionSummary{}, err
	}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r["type"] != "system" || r["subtype"] != "compact_boundary" {
			continue
		}
		boundaryID, _ := r["uuid"].(string)
		meta, _ := r["compactMetadata"].(map[string]any)
		if address.CompactionID != "" && string(address.CompactionID) != boundaryID {
			if meta != nil {
				if v, _ := meta["compactionId"].(string); v != string(address.CompactionID) {
					continue
				}
			} else {
				continue
			}
		}
		for j := i + 1; j < len(rows); j++ {
			u := rows[j]
			if u["type"] == "user" {
				if b, _ := u["isCompactSummary"].(bool); b {
					msg, _ := u["message"].(map[string]any)
					text := contentText(msg["content"])
					if text != "" {
						return sessiondata.CompactionSummary{Text: text}, nil
					}
				}
			}
		}
		if address.SourceCommandID == "" {
			break
		}
	}
	return sessiondata.CompactionSummary{}, sessiondata.ErrCompactionSummaryNotFound
}

func contentText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var parts []string
		for _, b := range x {
			m, _ := b.(map[string]any)
			if t, _ := m["text"].(string); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func (a *Adapter) prepareTurn(sessionID, messageUUID, text string, images []sessiondata.PromptImage) (turnInput, bool, error) {
	path, hasTranscript := a.transcriptPath(sessionID)
	workspace, permissionMode, model := "", "", ""
	resume := false
	if hasTranscript {
		scan, err := claudesessions.Scan(path)
		if err != nil {
			return turnInput{}, true, err
		}
		workspace = strings.TrimSpace(scan.Meta.Workspace)
		permissionMode = strings.TrimSpace(scan.Meta.PermissionMode)
		resume = claudesessions.FindResumable(a.home, sessionID)
		if workspace == "" {
			return turnInput{}, true, fmt.Errorf("claude session %q has no workspace in its transcript", sessionID)
		}
	} else {
		lease := a.leaseOf(sessionID)
		if lease == nil {
			return turnInput{}, false, fmt.Errorf("claude session %q: %w", sessionID, sessiondata.ErrPromptSessionNotFound)
		}
		workspace = lease.Dir
		permissionMode = lease.PermissionMode
		model = lease.Model
	}
	a.mu.Lock()
	if m := a.sessionModels[sessionID]; m != "" {
		model = m
	}
	a.mu.Unlock()
	if model == "" && a.settings != nil {
		model = a.settings.get(sessionID).Model
	}
	if model == "" && a.modelFromTranscriptCommand(sessionID) != "" {
		model = a.modelFromTranscriptCommand(sessionID)
	}
	if m := a.selectedPermission(sessionID); m != "" {
		permissionMode = m
	}
	if permissionMode == "" {
		permissionMode = a.defaultPermissionMode()
	}
	return turnInput{sessionID: sessionID, workspace: workspace, messageUUID: messageUUID, text: text, images: images, resume: resume, model: model, permissionMode: permissionMode}, hasTranscript, nil
}

func (a *Adapter) ReportsTurnOutcome() bool { return true }

func (a *Adapter) selectedPermission(sessionID string) string {
	a.mu.Lock()
	m := a.sessionPermissions[strings.TrimSpace(sessionID)]
	a.mu.Unlock()
	if m == "" && a.settings != nil {
		m = a.settings.get(sessionID).Permission
	}
	return m
}
