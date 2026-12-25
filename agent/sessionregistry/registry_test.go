package sessionregistry

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	dshconsumers "github.com/xhd2015/agent-pro/agent/dsh/consumers"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
)

// codexHome lays one Codex session out where the adapter's Find expects it.
func codexHome(t *testing.T, home, id, title, turnEnd string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rows := []map[string]any{
		{"timestamp": "2026-01-02T03:04:05.000Z", "type": "session_meta",
			"payload": map[string]any{"id": id, "timestamp": "2026-01-02T03:04:05.000Z", "cwd": "/tmp/" + id}},
		{"timestamp": "2026-01-02T03:04:06.000Z", "type": "event_msg",
			"payload": map[string]any{"type": "task_started", "turn_id": "t1"}},
		{"timestamp": "2026-01-02T03:04:06.100Z", "type": "response_item",
			"payload": map[string]any{"type": "message", "role": "user",
				"content": []map[string]any{{"type": "input_text", "text": "hello"}}}},
		{"timestamp": "2026-01-02T03:04:07.000Z", "type": "event_msg",
			"payload": map[string]any{"type": "thread_name_updated", "thread_name": title}},
		{"timestamp": "2026-01-02T03:04:08.000Z", "type": "event_msg",
			"payload": map[string]any{"type": turnEnd, "turn_id": "t1"}},
	}
	var body strings.Builder
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		body.Write(raw)
		body.WriteString("\n")
	}
	path := filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestRegistryListsCodexRowsThroughTheSharedFolds(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	codexHome(t, home, id, "travel-map 项目用途", "task_complete")

	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	row := rows[0]
	if row.Title != "travel-map 项目用途" {
		t.Fatalf("title = %q", row.Title)
	}

	if row.Outcome != dshconsumers.OutcomeCompleted {
		t.Fatalf("outcome = %q", row.Outcome)
	}
	if row.SourceID != "codex" || row.Runner != sessionactivity.RunnerCodex || row.Home != home {
		t.Fatalf("row lost its source: %+v", row)
	}
}

// A rollout the runner is still writing is the normal case, not an edge: the
// fold must keep answering after rows are appended, and the activity clock must
// move to the appended row. Falling back to the chat reader on an append parses
// the whole rollout again, which is what a growing 34MB Codex log made visible as
// a CPU peak.
func TestCodexReadStaysOnTheFoldWhileTheRolloutGrows(t *testing.T) {
	home := t.TempDir()
	id := "01a27cac-5e05-7791-b85d-c6b7413494f3"
	codexHome(t, home, id, "growing", "task_complete")
	dir := filepath.Join(home, "sessions", "2026", "01", "02")
	path := filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl")

	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
		CodexLive: codexLiveFake(id),
	})
	first, err := registry.Read("codex", id)
	if err != nil {
		t.Fatal(err)
	}
	if first.UpdatedAt == 0 || first.UpdatedAt != first.LastEventAt {
		t.Fatalf("settled read: updated=%d last=%d, want one folded clock", first.UpdatedAt, first.LastEventAt)
	}

	appendRow := func(row map[string]any) {
		t.Helper()
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if _, err := file.Write(append(raw, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	appendRow(map[string]any{"timestamp": "2026-01-02T03:05:00.000Z", "type": "event_msg",
		"payload": map[string]any{"type": "task_started", "turn_id": "t2"}})
	appendRow(map[string]any{"timestamp": "2026-01-02T03:05:01.000Z", "type": "response_item",
		"payload": map[string]any{"type": "function_call", "name": "shell", "call_id": "c1", "arguments": "{}"}})
	wantLast := time.Date(2026, 1, 2, 3, 5, 1, 0, time.UTC).UnixMilli()

	for i := 0; i < 3; i++ {
		snap, err := registry.Read("codex", id)
		if err != nil {
			t.Fatal(err)
		}
		if snap.UpdatedAt != wantLast || snap.LastEventAt != wantLast {
			t.Fatalf("read %d: updated=%d last=%d, want the appended row's time %d", i, snap.UpdatedAt, snap.LastEventAt, wantLast)
		}
		if !snap.Live || snap.Detail != "shell" {
			t.Fatalf("read %d: kind=%q detail=%q live=%v, want a live tool phase", i, snap.Kind, snap.Detail, snap.Live)
		}
	}
	if rows, err := registry.List("codex", 10); err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v err=%v", rows, err)
	}
}

// A Codex session's activity is answered from its own fold: workspace, title,
// outcome and the activity clock all come from folded rows. The clock proves it:
// the chat reader reported the rollout's StartedAt, the fold reports the newest
// event's own time.
func TestRegistryCodexReadAnswersFromTheFold(t *testing.T) {
	home := t.TempDir()
	id := "01a27cac-5e05-7791-b85d-c6b7413494f3"
	codexHome(t, home, id, "Parser", "task_complete")
	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
		CodexLive: func(string) (map[string]bool, error) { return map[string]bool{}, nil },
	})
	snap, err := registry.Read("codex", id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != sessionactivity.Idle || snap.Unanswered {
		t.Fatalf("kind=%q unanswered=%v", snap.Kind, snap.Unanswered)
	}
	if snap.Title != "Parser" {
		t.Fatalf("title = %q", snap.Title)
	}
	if snap.Workspace != "/tmp/"+id {
		t.Fatalf("workspace = %q", snap.Workspace)
	}
	if snap.Outcome != dshconsumers.OutcomeCompleted {
		t.Fatalf("outcome = %q", snap.Outcome)
	}
	wantLast := time.Date(2026, 1, 2, 3, 4, 8, 0, time.UTC).UnixMilli()
	if snap.LastEventAt != wantLast {
		t.Fatalf("lastEventAt = %d, want the newest row's time %d", snap.LastEventAt, wantLast)
	}
	if snap.UpdatedAt != wantLast {
		t.Fatalf("updatedAt = %d, want the newest row's time %d (not StartedAt)", snap.UpdatedAt, wantLast)
	}
}

// Two Codex homes can hold the same uuid -- a copied rollout directory is the
// ordinary way it happens. They must stay two sources, two cache directories and
// two rows, or the board merges two physical sessions into one thread.
func TestRegistryKeepsTwoHomesOfOneRunnerApart(t *testing.T) {
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	first := codexHome(t, t.TempDir(), id, "first home", "task_complete")
	second := codexHome(t, t.TempDir(), id, "second home", "task_complete")
	cacheRoot := t.TempDir()

	registry := New(Options{
		Sources: []Source{
			{ID: "codex-a", Runner: sessionactivity.RunnerCodex, Home: first},
			{ID: "codex-b", Runner: sessionactivity.RunnerCodex, Home: second},
		},
		CacheRoot: cacheRoot,
	})
	warmRegistry(t, registry)
	rowsA, err := registry.List("codex-a", 10)
	if err != nil {
		t.Fatal(err)
	}
	warmRegistry(t, registry)
	rowsB, err := registry.List("codex-b", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rowsA) != 1 || len(rowsB) != 1 {
		t.Fatalf("rows a=%d b=%d", len(rowsA), len(rowsB))
	}
	if rowsA[0].Title == rowsB[0].Title {
		t.Fatalf("both homes answered with %q: the fold records are shared", rowsA[0].Title)
	}
	dirA, dirB := registry.CacheDir("codex-a"), registry.CacheDir("codex-b")
	if dirA == "" || dirA == dirB {
		t.Fatalf("cache dirs a=%q b=%q", dirA, dirB)
	}
	for _, dir := range []string{dirA, dirB} {
		if strings.HasPrefix(dir, first) || strings.HasPrefix(dir, second) {
			t.Fatalf("fold cache %q was written into a foreign Codex home", dir)
		}
	}
}

// The pinned DSH home keeps the record directory it has always had; every other
// source lives under the cache root.
func TestCacheDirFollowsThePinnedHome(t *testing.T) {
	pinned := t.TempDir()
	got, err := CacheDirForSource(Source{Runner: sessionactivity.RunnerDSH, Home: pinned}, pinned)
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(pinned, "consumers") {
		t.Fatalf("pinned dsh cache = %q", got)
	}

	other := t.TempDir()
	root := t.TempDir()
	got, err = CacheDirForSourceIn(Source{Runner: sessionactivity.RunnerDSH, Home: other}, pinned, root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, root) {
		t.Fatalf("a second dsh home wrote to %q", got)
	}

	codexHomeDir := t.TempDir()
	got, err = CacheDirForSourceIn(Source{Runner: sessionactivity.RunnerCodex, Home: codexHomeDir}, pinned, root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(got, codexHomeDir) {
		t.Fatalf("codex cache = %q, inside the Codex home", got)
	}

	// Same runner, two homes: two directories.
	one, _ := CacheDirForSourceIn(Source{Runner: sessionactivity.RunnerCodex, Home: "/a"}, pinned, root)
	two, _ := CacheDirForSourceIn(Source{Runner: sessionactivity.RunnerCodex, Home: "/b"}, pinned, root)
	if one == two {
		t.Fatalf("two codex homes share %q", one)
	}
}

// A runner with no adapter says so, and says it the same way every time.
func TestRegistryRefusesARunnerWithoutAnAdapter(t *testing.T) {
	registry := New(Options{
		Sources:   []Source{{ID: "cmd", Runner: "commandcode", Home: "/tmp/nope"}},
		CacheRoot: t.TempDir(),
	})
	if _, err := registry.List("cmd", 10); err == nil || !strings.Contains(err.Error(), ErrUnsupported.Error()) {
		t.Fatalf("err = %v", err)
	}
	if caps := registry.Caps("cmd"); caps.List || caps.Send {
		t.Fatalf("caps = %+v", caps)
	}
}

// The capability table is the whole per-runner difference the UI sees.
func TestCapabilitiesArePerRunner(t *testing.T) {
	dsh := CapsForRunner(sessionactivity.RunnerDSH)
	if !dsh.Send || !dsh.Command || !dsh.Swap || !dsh.Model || !dsh.ModelCatalog || !dsh.List || !dsh.StreamTranscript || !dsh.Queue {
		t.Fatalf("dsh caps = %+v", dsh)
	}
	codex := CapsForRunner(sessionactivity.RunnerCodex)
	if !codex.List || !codex.Live || !codex.Transcript || !codex.Send {
		t.Fatalf("codex caps = %+v", codex)
	}
	// The session page is DSH's own application; Codex has no web page and
	// answers a native TUI instead. The two bits are separate facts.
	if !dsh.SessionPage || dsh.TUI {
		t.Fatalf("dsh page/tui caps = %+v", dsh)
	}
	if codex.SessionPage || !codex.TUI {
		t.Fatalf("codex page/tui caps = %+v", codex)
	}
	if grok := CapsForRunner(sessionactivity.RunnerGrok); grok.SessionPage || grok.TUI {
		t.Fatalf("grok advertises a page or TUI it does not have: %+v", grok)
	}
	if !codex.SessionOwner || dsh.SessionOwner {
		t.Fatalf("owner capability: codex=%v dsh=%v", codex.SessionOwner, dsh.SessionOwner)
	}
	if grok := CapsForRunner(sessionactivity.RunnerGrok); grok.SessionOwner {
		t.Fatalf("grok advertises owner inspection it does not have: %+v", grok)
	}
	if !codex.LiveHosting || dsh.LiveHosting {
		t.Fatalf("live hosting capability: codex=%v dsh=%v", codex.LiveHosting, dsh.LiveHosting)
	}
	// Grok hosts sessions in an interactive terminal too, and its adapter answers
	// the list: the Agents section draws it without a process scan of its own.
	if grok := CapsForRunner(sessionactivity.RunnerGrok); !grok.LiveHosting {
		t.Fatalf("grok lost its live hosting capability: %+v", grok)
	}
	// The actions on an existing session: DSH offers all of them -- archive,
	// fork, edit, inject, compact into a new session, and the session's model
	// route. Codex forks a thread into another checkout and archives its own
	// threads, and has no sequence edit, injection, compact-into-new or model
	// route read. A runner that cannot do an action must not advertise it, so
	// the surface never draws a dead control.
	if !dsh.Archive || !dsh.Fork || !dsh.Edit || !dsh.Inject || !dsh.Compact || !dsh.SessionModel {
		t.Fatalf("dsh lost its session actions: %+v", dsh)
	}
	if !codex.Archive || !codex.Fork {
		t.Fatalf("codex lost the fork and archive it implements: %+v", codex)
	}
	if codex.Edit || codex.Inject || codex.Compact || codex.SessionModel {
		t.Fatalf("codex advertises session actions it does not have: %+v", codex)
	}
	if grok := CapsForRunner(sessionactivity.RunnerGrok); grok.Archive || grok.Fork || grok.Edit || grok.Inject || grok.Compact || grok.SessionModel {
		t.Fatalf("grok advertises session actions it does not have: %+v", grok)
	}
	// Codex's models are its own: the service lists them and records a pick on
	// the thread, so both the catalog and the selection are advertised.
	if !codex.Model || !codex.ModelCatalog {
		t.Fatalf("codex lost its model capabilities: %+v", codex)
	}
	if codex.StreamTranscript {
		t.Fatalf("codex advertises a live transcript feed this build cannot serve: %+v", codex)
	}
	if !codex.Command || codex.Swap {
		t.Fatalf("codex advertises a write this build cannot do: %+v", codex)
	}
	// Live session events: Codex's app-server notifications, and DSH's own fold.
	// The two share the capability because they answer the same question; the
	// difference is where the change comes from, which is the adapter's business
	// and not the table's.
	if !codex.Subscribe {
		t.Fatalf("codex lost its live event subscription capability: %+v", codex)
	}
	if !dsh.Subscribe {
		t.Fatalf("dsh lost its live event subscription capability: %+v", dsh)
	}
	// Both runners can answer a compaction fold's summary text through their
	// adapter: DSH through its daemon RPC, Codex from the rollout it recorded.
	if !dsh.CompactionSummary || !codex.CompactionSummary {
		t.Fatalf("a runner lost its compaction summary capability: dsh=%+v codex=%+v", dsh, codex)
	}
	if CapsForRunner(sessionactivity.RunnerGrok).CompactionSummary {
		t.Fatalf("grok advertises a compaction summary read it does not implement: %+v", CapsForRunner(sessionactivity.RunnerGrok))
	}
	// Session controls: DSH pauses/continues and cancels; Codex only interrupts.
	if !dsh.Pause || !dsh.Interrupt || !codex.Interrupt || codex.Pause {
		t.Fatalf("session control caps: dsh=%+v codex=%+v", dsh, codex)
	}
	if CapsForRunner(sessionactivity.RunnerGrok).Interrupt {
		t.Fatalf("grok advertises an interrupt it does not implement: %+v", CapsForRunner(sessionactivity.RunnerGrok))
	}
	// Session creation: the two DSH kinds and Codex open sessions of their own.
	if !dsh.Create || !codex.Create || CapsForRunner(sessionactivity.RunnerGrok).Create {
		t.Fatalf("create caps: dsh=%+v codex=%+v grok=%+v", dsh, codex, CapsForRunner(sessionactivity.RunnerGrok))
	}
	// Codex can be launched on an llm-proxy model (its adapter states the
	// protocols it speaks); dsh's list is its own deployment, so the bit is off.
	if !codex.LLMProxyModels {
		t.Fatalf("codex lost its llm-proxy capability: %+v", codex)
	}
	if dsh.LLMProxyModels || CapsForRunner(sessionactivity.RunnerGrok).LLMProxyModels {
		t.Fatalf("a runner without a proxy launch route advertises one: dsh=%+v grok=%+v", dsh, CapsForRunner(sessionactivity.RunnerGrok))
	}
	// Codex has no queue of its own: its pending message is a transcript
	// bubble, and a queue read is not an action it owes.
	if codex.Queue {
		t.Fatalf("codex advertises a queue it does not have: %+v", codex)
	}
	// Questions are the DSH adapter's: it reads the ask its log recorded and posts
	// the batch on the session's own daemon. Codex has no question route, and the
	// table must not claim one -- a card drawn from a false bit is a Send that
	// fails after the reader chose.
	if !dsh.Questions {
		t.Fatalf("dsh lost its question capability: %+v", dsh)
	}
	if codex.Questions {
		t.Fatalf("codex advertises a question route this build cannot serve: %+v", codex)
	}
	if unknown := CapsForRunner("execlaude"); unknown.List {
		t.Fatalf("unknown runner advertises %+v", unknown)
	}
}

func TestCapabilitiesOverlayPromptInterfaces(t *testing.T) {
	caps := Capabilities{List: true, Send: true}.WithPromptCapabilities(sessionadapter.PromptCapabilities{
		Send: true, SendSteer: true, SteerPending: false,
	})
	if !caps.List || !caps.Send || !caps.SendSteer || caps.SteerPending {
		t.Fatalf("overlaid caps = %+v", caps)
	}
}

// The question bit is the adapter's interfaces, not its runner's name: one bit
// because the page's card needs both halves, and false when either is missing.
func TestCapabilitiesOverlayQuestionInterfaces(t *testing.T) {
	both := Capabilities{List: true}.WithQuestionCapabilities(sessionadapter.QuestionCapabilities{Read: true, Answer: true})
	if !both.List || !both.Questions {
		t.Fatalf("overlaid caps = %+v", both)
	}
	// A runner that lists an ask but cannot deliver an answer draws no answerable
	// card, so it does not advertise the capability.
	readOnly := Capabilities{List: true}.WithQuestionCapabilities(sessionadapter.QuestionCapabilities{Read: true})
	if readOnly.Questions {
		t.Fatalf("a read-only question adapter claimed the capability: %+v", readOnly)
	}
}

// The command bit is the adapter interface, not its runner's name: a source
// whose adapter cannot run commands loses the bit even though the static table
// lists one for its kind.
// The subscription bit is the adapter interface, not its runner's name.
func TestCapabilitiesOverlaySubscriptionInterfaces(t *testing.T) {
	caps := Capabilities{List: true}.WithSubscriptionCapabilities(sessionadapter.SubscriptionCapabilities{Subscribe: true})
	if !caps.List || !caps.Subscribe {
		t.Fatalf("overlaid caps = %+v", caps)
	}
	missing := Capabilities{Subscribe: true}.WithSubscriptionCapabilities(sessionadapter.SubscriptionCapabilities{})
	if missing.Subscribe {
		t.Fatalf("an adapter without subscriptions kept the bit: %+v", missing)
	}
}

// The compaction summary bit is the adapter interface, not its runner's name.
func TestCapabilitiesOverlayCompactionSummaryInterfaces(t *testing.T) {
	caps := Capabilities{List: true}.WithCompactionSummaryCapabilities(sessionadapter.CompactionSummaryCapabilities{Read: true})
	if !caps.List || !caps.CompactionSummary {
		t.Fatalf("overlaid caps = %+v", caps)
	}
	missing := Capabilities{CompactionSummary: true}.WithCompactionSummaryCapabilities(sessionadapter.CompactionSummaryCapabilities{})
	if missing.CompactionSummary {
		t.Fatalf("an adapter without summary reads kept the bit: %+v", missing)
	}
}

func TestCapabilitiesOverlayCompactionRulesInterfaces(t *testing.T) {
	caps := Capabilities{List: true}.WithCompactionRulesCapabilities(sessionadapter.CompactionRulesCapabilities{Read: true})
	if !caps.List || !caps.CompactionRules {
		t.Fatalf("overlaid caps = %+v", caps)
	}
	writeOnly := Capabilities{}.WithCompactionRulesCapabilities(sessionadapter.CompactionRulesCapabilities{Write: true})
	if !writeOnly.CompactionRules {
		t.Fatalf("a write-only adapter lost the bit: %+v", writeOnly)
	}
	missing := Capabilities{CompactionRules: true}.WithCompactionRulesCapabilities(sessionadapter.CompactionRulesCapabilities{})
	if missing.CompactionRules {
		t.Fatalf("an adapter without compaction rules kept the bit: %+v", missing)
	}
	for _, runner := range []string{sessionactivity.RunnerDSH, sessionactivity.RunnerCodex} {
		if CapsForRunner(runner).CompactionRules {
			t.Fatalf("static table claimed compaction rules for %s before any adapter implements them", runner)
		}
	}
}

// The usage query bit is the adapter interface, not its runner's name.
func TestCapabilitiesOverlayUsageQueryInterfaces(t *testing.T) {
	caps := Capabilities{List: true}.WithUsageQueryCapabilities(sessionadapter.UsageQueryCapabilities{Read: true})
	if !caps.List || !caps.UsageQuery {
		t.Fatalf("overlaid caps = %+v", caps)
	}
	missing := Capabilities{UsageQuery: true}.WithUsageQueryCapabilities(sessionadapter.UsageQueryCapabilities{})
	if missing.UsageQuery {
		t.Fatalf("an adapter without usage query kept the bit: %+v", missing)
	}
	for _, runner := range []string{sessionactivity.RunnerDSH, sessionactivity.RunnerCodex, sessionactivity.RunnerGrok} {
		if CapsForRunner(runner).UsageQuery {
			t.Fatalf("static table claimed usage query for %s before any adapter implements it", runner)
		}
	}
}

// The session transfer bits are declared per source by the adapter, never by
// the static runner table: dsh and dsh-go share one runner kind, so only the
// adapter's own Source knows which backend serves the file-level endpoints.
func TestCapabilitiesOverlaySessionTransferInterfaces(t *testing.T) {
	caps := Capabilities{List: true}.WithSessionTransferCapabilities(sessionadapter.SessionTransferCapabilities{Export: true, Import: true})
	if !caps.List || !caps.SessionExport || !caps.SessionImport || caps.SessionDelete {
		t.Fatalf("overlaid caps = %+v", caps)
	}
	missing := Capabilities{SessionExport: true, SessionImport: true, SessionDelete: true}.
		WithSessionTransferCapabilities(sessionadapter.SessionTransferCapabilities{})
	if missing.SessionExport || missing.SessionImport || missing.SessionDelete {
		t.Fatalf("an adapter declaring no transfer kept the bits: %+v", missing)
	}
	for _, runner := range []string{sessionactivity.RunnerDSH, sessionactivity.RunnerCodex, sessionactivity.RunnerGrok} {
		caps := CapsForRunner(runner)
		if caps.SessionExport || caps.SessionImport || caps.SessionDelete {
			t.Fatalf("static table claimed session transfer for %s before any adapter declares it: %+v", runner, caps)
		}
	}
}

func TestCapabilitiesOverlaySessionControlInterfaces(t *testing.T) {
	dsh := Capabilities{}.WithSessionControlCapabilities(sessionadapter.SessionControlCapabilities{Pause: true, Continue: true, Cancel: true})
	if !dsh.Pause || !dsh.Interrupt {
		t.Fatalf("dsh control caps = %+v", dsh)
	}
	// Pause without continue is not a usable contract: the row would offer a
	// suspend the session could never leave.
	half := Capabilities{}.WithSessionControlCapabilities(sessionadapter.SessionControlCapabilities{Pause: true})
	if half.Pause {
		t.Fatalf("pause without continue claimed the pair: %+v", half)
	}
	codex := Capabilities{}.WithSessionControlCapabilities(sessionadapter.SessionControlCapabilities{Cancel: true})
	if codex.Pause || !codex.Interrupt {
		t.Fatalf("codex control caps = %+v", codex)
	}
}

func TestCapabilitiesOverlaySessionCreationInterfaces(t *testing.T) {
	with := Capabilities{}.WithSessionCreationCapabilities(sessionadapter.SessionCreationCapabilities{Create: true, Draft: true})
	if !with.Create || !with.Draft {
		t.Fatalf("create caps = %+v", with)
	}
	if (Capabilities{}).WithSessionCreationCapabilities(sessionadapter.SessionCreationCapabilities{}).Create {
		t.Fatal("an adapter without creation kept the bit")
	}
	if (Capabilities{Create: true}).WithSessionCreationCapabilities(sessionadapter.SessionCreationCapabilities{Create: true}).Draft {
		t.Fatal("an adapter without a draft composer kept the draft bit")
	}
}

func TestCapabilitiesOverlayCommandInterfaces(t *testing.T) {
	executor := Capabilities{List: true}.WithCommandCapabilities(sessionadapter.CommandCapabilities{Execute: true, ModelSelection: true})
	if !executor.List || !executor.Command {
		t.Fatalf("overlaid caps = %+v", executor)
	}
	missing := Capabilities{Command: true}.WithCommandCapabilities(sessionadapter.CommandCapabilities{})
	if missing.Command {
		t.Fatalf("an adapter without commands kept the bit: %+v", missing)
	}
}

// An interrupted Codex turn is aborted, not idle and not running.
func TestRegistryReadsAnInterruptedTurnAsAborted(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	codexHome(t, home, id, "interrupted", "turn_aborted")
	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Outcome != dshconsumers.OutcomeAborted {
		t.Fatalf("rows = %+v", rows)
	}
}

// A Codex session that was never renamed is named after its opening message:
// the shared title fold watches only `session/title`, which Codex emits on a
// rename and at no other time.
func TestCodexTitleFallsBackToTheOpeningMessage(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	codexHome(t, home, id, "", "task_complete")
	registry := New(Options{
		Sources:         []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot:       t.TempDir(),
		RunnerConsumers: map[string][]dshconsumers.Consumer{"codex": {codexTitle()}},
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Title != "hello" {
		t.Fatalf("rows = %+v", rows)
	}
}

// A row is not named after an injected document: Codex opens many sessions with
// an AGENTS.md or playbook dump, and a board of those reads as one repeated name.
func TestCodexTitleSkipsTheInjectedPreamble(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	dir := filepath.Join(home, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	user := func(text string) map[string]any {
		return map[string]any{"timestamp": "2026-01-02T03:04:06.100Z", "type": "response_item",
			"payload": map[string]any{"type": "message", "role": "user",
				"content": []map[string]any{{"type": "input_text", "text": text}}}}
	}
	rows := []map[string]any{
		{"timestamp": "2026-01-02T03:04:05.000Z", "type": "session_meta",
			"payload": map[string]any{"id": id, "timestamp": "2026-01-02T03:04:05.000Z", "cwd": "/tmp/" + id}},
		user("# AGENTS.md instructions for /tmp/project\n\nread these rules"),
		user("这个项目是做什么的？"),
		{"timestamp": "2026-01-02T03:04:08.000Z", "type": "event_msg",
			"payload": map[string]any{"type": "task_complete", "turn_id": "t1"}},
	}
	var body strings.Builder
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		body.Write(raw)
		body.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl"), []byte(body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	registry := New(Options{
		Sources:         []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot:       t.TempDir(),
		RunnerConsumers: map[string][]dshconsumers.Consumer{"codex": {codexTitle()}},
	})
	warmRegistry(t, registry)
	got, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Title != "这个项目是做什么的？" {
		t.Fatalf("rows = %+v", got)
	}
}

// A launcher's page envelope is not the name: the question it wraps is.
func TestCodexTitleUnwrapsThePageEnvelope(t *testing.T) {
	cases := []struct{ in, want string }{
		{
			"Playbook: /Users/x/.spl/ai-workshop/sessions/x/SYSTEM.md\n\nPage: https://dev-port-8425.xhd2015.xyz/ai-workshop/prds/922\n\nThe user said:\n生成 Coding Plan",
			"生成 Coding Plan",
		},
		{
			"Notice: the user switched page.\nFrom: https://a/x\nTo: http://b/x\n\nPage: http://b/x\n\nThe user said:\n排查报告刷新耗时问题",
			"排查报告刷新耗时问题",
		},
		{"Notice: the user switched page.\nFrom: https://a/x\nTo: http://b/x", ""},
		{"# AGENTS.md instructions for /tmp/project\n\n<INSTRUCTIONS>\nrules", ""},
		{"这个项目是做什么的？", "这个项目是做什么的？"},
	}
	for _, tc := range cases {
		if got := codexsessions.TitleFromUserText(tc.in); got != tc.want {
			t.Fatalf("TitleFromUserText(%.40q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A launcher envelope can also arrive as its own message before the question, so
// a title fold that only strips the first one leaves the page URL in place.
// Every skipped envelope lets the next user message name the thread.
func TestCodexTitleKeepsLookingPastSeveralEnvelopes(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	dir := filepath.Join(home, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	user := func(text string) map[string]any {
		return map[string]any{"timestamp": "2026-01-02T03:04:06.100Z", "type": "response_item",
			"payload": map[string]any{"type": "message", "role": "user",
				"content": []map[string]any{{"type": "input_text", "text": text}}}}
	}
	rows := []map[string]any{
		{"timestamp": "2026-01-02T03:04:05.000Z", "type": "session_meta",
			"payload": map[string]any{"id": id, "timestamp": "2026-01-02T03:04:05.000Z", "cwd": "/tmp/" + id}},
		user("# AGENTS.md instructions for /tmp/project\n\n<INSTRUCTIONS>\nrules"),
		user("Playbook: /Users/x/.spl/x/SYSTEM.md\n\nPage: https://dev/x\n\nThe user said:\n"),
		user("Notice: the user switched page.\nFrom: https://a/x\nTo: http://b/x\n\nPage: http://b/x"),
		user("排查报告刷新耗时问题"),
		{"timestamp": "2026-01-02T03:04:09.000Z", "type": "event_msg",
			"payload": map[string]any{"type": "task_complete", "turn_id": "t1"}},
	}
	var body strings.Builder
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		body.Write(raw)
		body.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl"), []byte(body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	registry := New(Options{
		Sources:         []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot:       t.TempDir(),
		RunnerConsumers: map[string][]dshconsumers.Consumer{"codex": {codexTitle()}},
	})
	warmRegistry(t, registry)
	got, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Title != "排查报告刷新耗时问题" {
		t.Fatalf("rows = %+v", got)
	}
}

// A directory the process does not serve has no daemon to testify about it, so
// the reader can only abstain. The fold over that directory's own log still
// knows whether the newest turn closed, and a settled row must not be reported
// as unknown forever.
func TestRegistryReadsAForeignDSHHomeFromItsOwnFold(t *testing.T) {
	home := t.TempDir()
	const id = "session-foreign"
	dir := filepath.Join(home, "sessions", "project", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A header, a turn that opened and then closed: settled, not unknown.
	rows := []string{
		`{"type":"session","version":4,"id":"` + id + `","createdAt":10,"cwd":"/workspace","isSeeded":false,"delegationDepth":0,"agentPreset":"std-no-subagent"}`,
		`{"type":"session/title","seq":1,"time":11,"data":{"title":"foreign","source":{"kind":"user"}}}`,
		`{"type":"turn/start","seq":2,"time":12,"data":{"turn":1}}`,
		`{"type":"turn/end","seq":3,"time":13,"data":{"turn":1,"reason":{"kind":"completed"}}}`,
	}
	if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	registry := New(Options{
		Sources:   []Source{{ID: "dsh-foreign", Runner: sessionactivity.RunnerDSH, Home: home}},
		CacheRoot: t.TempDir(),
	})
	snap, err := registry.Read("dsh-foreign", id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Unanswered {
		t.Fatalf("a settled foreign session was reported unanswered: %+v", snap)
	}
	if snap.Kind != sessionactivity.Idle {
		t.Fatalf("kind = %q, want idle", snap.Kind)
	}
	if snap.Home != home {
		t.Fatalf("home = %q, want %q", snap.Home, home)
	}
	if snap.Live {
		t.Fatal("a closed turn reported as live")
	}
}

// An interrupted turn in a foreign home is a failure, not idle: the fold is the
// only thing that can tell them apart there.
func TestRegistryReadsAnInterruptedForeignTurnAsError(t *testing.T) {
	home := t.TempDir()
	const id = "session-foreign-abort"
	dir := filepath.Join(home, "sessions", "project", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rows := []string{
		`{"type":"session","version":4,"id":"` + id + `","createdAt":10,"cwd":"/workspace","isSeeded":false,"delegationDepth":0,"agentPreset":"std-no-subagent"}`,
		`{"type":"turn/start","seq":1,"time":12,"data":{"turn":1}}`,
		`{"type":"turn/end","seq":2,"time":13,"data":{"turn":1,"reason":{"kind":"aborted"}}}`,
	}
	if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	registry := New(Options{
		Sources:   []Source{{ID: "dsh-foreign", Runner: sessionactivity.RunnerDSH, Home: home}},
		CacheRoot: t.TempDir(),
	})
	snap, err := registry.Read("dsh-foreign", id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != sessionactivity.Aborted {
		t.Fatalf("kind = %q, want aborted (%+v)", snap.Kind, snap)
	}
}

// A stale-answer abstention is a decision, not a missing answer. The fold it
// abstained over is exactly what the answer was too old to testify about, so
// falling back to that fold would turn the abstention straight back into the
// settled word it refused.
func TestRegistryKeepsAStaleAnswerAbstention(t *testing.T) {
	home := t.TempDir()
	const id = "session-stale-abstain"
	dir := filepath.Join(home, "sessions", "project", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rows := []string{
		`{"type":"session","version":4,"id":"` + id + `","createdAt":10,"cwd":"/workspace","isSeeded":false,"delegationDepth":0,"agentPreset":"std-no-subagent"}`,
		`{"type":"turn/start","seq":1,"time":12,"data":{"turn":1}}`,
		`{"type":"turn/end","seq":2,"time":13,"data":{"turn":1,"reason":{"kind":"completed"}}}`,
	}
	if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	registry := New(Options{
		Sources:   []Source{{ID: "dsh-foreign", Runner: sessionactivity.RunnerDSH, Home: home}},
		CacheRoot: t.TempDir(),
	})
	source := sessionactivity.Source{Runner: sessionactivity.RunnerDSH, Home: home}
	sessionactivity.RegisterSourceProbe(source, sessionactivity.Probe{
		RunStatus: func(string, string) sessionactivity.Lookup {
			return sessionactivity.Lookup{Present: true, Answered: true, At: time.UnixMilli(1000)}
		},
		Outcome: func(string, string) sessionactivity.DurableOutcome {
			return sessionactivity.DurableOutcome{
				Known: true, Current: true,
				Last:     dshconsumers.OutcomeCompleted,
				Modified: time.UnixMilli(2000),
			}
		},
		Writers: func(string, string) (bool, bool) { return false, true },
	})
	t.Cleanup(func() { sessionactivity.UnregisterSourceProbe(source) })

	snap, err := registry.Read("dsh-foreign", id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind == sessionactivity.Idle {
		t.Fatalf("a stale answer was decided as idle from the fold: %+v", snap)
	}
	if snap.Detail != sessionactivity.DetailLogAhead || !snap.Unanswered {
		t.Fatalf("%+v, want the log-ahead placeholder", snap)
	}
}

// A Codex row and its detail card answer the same phase question through the same
// function. They used to differ: the listing read the folded turn state, which can
// tell an interrupted turn from a finished one, while the card read the last chat
// message, which cannot.
func TestCodexListAndReadAgreeOnAnInterruptedTurn(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	// turn_aborted: the turn never completed, which the fold records and the last
	// message does not.
	codexHome(t, home, id, "interrupted one", "turn_aborted")

	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	listed := rows[0]
	if listed.Phase == "" {
		t.Fatalf("the listing reported no phase: %+v", listed)
	}

	read, err := registry.Read("codex", id)
	if err != nil {
		t.Fatal(err)
	}
	if string(read.Kind) != listed.Phase {
		t.Fatalf("card phase = %q, listing phase = %q", read.Kind, listed.Phase)
	}
	if read.Live != listed.Live {
		t.Fatalf("card live = %v, listing live = %v", read.Live, listed.Live)
	}
	if read.Kind != sessionactivity.Aborted {
		t.Fatalf("an interrupted turn read as %q, want aborted", read.Kind)
	}
}

// The same agreement for a turn that completed.
func TestCodexListAndReadAgreeOnASettledTurn(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	codexHome(t, home, id, "finished one", "task_complete")

	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v err=%v", rows, err)
	}
	read, err := registry.Read("codex", id)
	if err != nil {
		t.Fatal(err)
	}
	if string(read.Kind) != rows[0].Phase {
		t.Fatalf("card phase = %q, listing phase = %q", read.Kind, rows[0].Phase)
	}
	if read.Kind != sessionactivity.Idle {
		t.Fatalf("a settled turn read as %q, want idle", read.Kind)
	}
}

// The capability table must not claim a runner this build cannot enumerate. Grok
// has a live reader and a transcript, but no Log adapter, so List says no.
func TestGrokCapsDoNotClaimList(t *testing.T) {
	caps := CapsForRunner(sessionactivity.RunnerGrok)
	if caps.List {
		t.Fatal("the table claims grok can be listed")
	}
	if !caps.Live || !caps.Transcript {
		t.Fatalf("grok lost the capabilities it has: %+v", caps)
	}
	// And the registry agrees with the table rather than with a runner name.
	registry := New(Options{Sources: []Source{
		{ID: "grok", Runner: sessionactivity.RunnerGrok, Home: t.TempDir()},
	}})
	if _, err := registry.List("grok", 10); err == nil {
		t.Fatal("List returned rows for a runner the table says cannot be listed")
	}
}

// A source that arrives without an id is named by the one id rule, the same one
// settings and the CLI use: three schemes is three ways for a stored row to reach
// the index under a name nobody looks up.
func TestRegistryNamesASourceWithTheSharedIDRule(t *testing.T) {
	home := t.TempDir()
	registry := New(Options{Sources: []Source{
		{Runner: sessionactivity.RunnerDSH, Home: home},
		{ID: "kept", Runner: sessionactivity.RunnerCodex, Home: t.TempDir()},
	}})
	sources := registry.Sources()
	if len(sources) != 2 {
		t.Fatalf("sources = %+v", sources)
	}
	if want := sessionactivity.SourceID(sessionactivity.RunnerDSH, home); sources[0].ID != want {
		t.Fatalf("id = %q, want %q", sources[0].ID, want)
	}
	if sources[1].ID != "kept" {
		t.Fatalf("an explicit id was replaced: %q", sources[1].ID)
	}
	// The rule is stable and directory-scoped: same directory, same id; another
	// directory of the same runner, another id.
	if sessionactivity.SourceID("dsh", home) != sessionactivity.SourceID("DSH", home+"") {
		t.Fatal("the id is case-sensitive")
	}
	if sessionactivity.SourceID("codex", home) == sessionactivity.SourceID("codex", t.TempDir()) {
		t.Fatal("two directories share one id")
	}
	if sessionactivity.SourceID("codex", "") != "codex" {
		t.Fatal("a directory-less source is not its runner")
	}
}

// The fold decides the phase; it does not know where a Codex session lives.
//
// Read() used to return the fold's snapshot outright, which threw away the
// workspace and title the chat reader had just read from the rollout. That is why
// a Codex row showed no directory while its own session_meta carried one.
func TestRegistryReadKeepsTheWorkspaceTheFoldCannotKnow(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	codexHome(t, home, id, "travel-map 项目用途", "task_complete")

	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
	})
	snap, err := registry.Read("codex", id)
	if err != nil {
		t.Fatal(err)
	}
	want := "/tmp/" + id
	if snap.Workspace != want {
		t.Fatalf("workspace = %q, want %q", snap.Workspace, want)
	}
	// The fixture's own chat reader answers the first user message here, not the
	// thread name; what matters is that the fold did not blank it.
	if snap.Title == "" {
		t.Fatal("the fold blanked the title the chat reader supplied")
	}
}

// A Codex home with thousands of rollouts costs a first directory walk that a
// driver-bearing caller can answer from Codex's own SQLite index instead. The
// id in the answer is the proof the hook was used: it names a rollout the home
// on disk does not hold, so a catalogue walk could not have produced it.
func TestRegistryListsCodexFromTheCallersIndex(t *testing.T) {
	home := t.TempDir()
	onDisk := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	codexHome(t, home, onDisk, "on disk", "task_complete")
	// A rollout both sides know keeps the later of the two times; pin the file's
	// so the assertion below is about the index winning, not about how recently
	// the fixture happened to be written.
	files, globErr := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*.jsonl"))
	if globErr != nil || len(files) != 1 {
		t.Fatalf("fixture rollout not found: %v %v", files, globErr)
	}
	old := time.UnixMilli(1)
	if err := os.Chtimes(files[0], old, old); err != nil {
		t.Fatal(err)
	}

	var gotHome string
	var gotLimit int
	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
		CodexRecent: func(home string, limit int) ([]codexsessions.Rollout, error) {
			gotHome, gotLimit = home, limit
			return []codexsessions.Rollout{
				{ID: "from-index-newer", UpdatedAt: 2_000},
				{ID: onDisk, UpdatedAt: 1_000},
			}, nil
		},
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	// The hook is the driver's index reader: it is asked for one snapshot's worth
	// of rows, not for the caller's page size, because the cache and the recent
	// sweep both decide what the listing finally keeps.
	if gotHome != home || gotLimit != 200 {
		t.Fatalf("hook called with (%q, %d), want (%q, 200)", gotHome, gotLimit, home)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].ID != "from-index-newer" {
		t.Fatalf("first row = %q, want the index's newest", rows[0].ID)
	}
	// The row the home does hold still gets its folded title: the listing decides
	// which sessions exist, the fold still names the ones it can read.
	if rows[1].ID != onDisk || rows[1].Title != "on disk" {
		t.Fatalf("disk row = %+v", rows[1])
	}
}

// A hook that fails must not hide the home: the codex driver falls back to the
// session catalogue, which answers the same question from the tree.
func TestRegistryFallsBackWhenTheCodexIndexFails(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-a9715d58831f"
	codexHome(t, home, id, "from the tree", "task_complete")
	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
		CodexRecent: func(string, int) ([]codexsessions.Rollout, error) {
			return nil, errTestIndex
		},
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil {
		t.Fatalf("an unreadable index failed the listing: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("rows = %+v, want the catalogue's row", rows)
	}
}

var errTestIndex = errors.New("index unavailable")

// A cold source answers the list at once with no rows: the scan runs behind the
// call, so the board keeps its stored rows and gets these on the next read.
func TestRegistryColdSourceDoesNotScanOnTheCall(t *testing.T) {
	dshsessions.ResetInspectCache()
	home := t.TempDir()
	for i := 0; i < 20; i++ {
		id := "session-" + string(rune('a'+i))
		dir := filepath.Join(home, "sessions", "project-"+string(rune('a'+i)), id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		header, err := json.Marshal(map[string]any{
			"type": "session", "version": 4, "id": id, "createdAt": 10,
			"cwd": "/work/" + id, "isSeeded": false, "delegationDepth": 0,
			"agentPreset": "std-no-subagent",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), append(header, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	registry := New(Options{
		Sources:   []Source{{ID: "dsh", Runner: sessionactivity.RunnerDSH, Home: home}},
		CacheRoot: t.TempDir(),
	})
	rows, err := registry.List("dsh", 10)
	if err != nil {
		t.Fatalf("a cold source failed the list: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("a cold list answered %d rows before any build; it waited for a scan", len(rows))
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows, err = registry.List("dsh", 10)
		if err == nil && len(rows) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the rows never appeared after the background build")
}

// warmRegistry fills every source's snapshot before a test reads it. A cold
// source answers empty by contract -- the build runs behind the caller -- and a
// test that wants rows asks for the build explicitly.
func warmRegistry(t *testing.T, r *Registry) {
	t.Helper()
	for _, src := range r.Sources() {
		if err := r.Refresh(src.ID); err != nil {
			t.Fatalf("refresh %s: %v", src.ID, err)
		}
	}
}

// A cold source must not hide the sessions that are running right now: they are
// known without the build. The list says it is warming so the caller can keep
// its stored rows and say the card is partial.
func TestColdListKeepsRunningSessionsAndSaysWarming(t *testing.T) {
	home := t.TempDir()
	release := make(chan struct{})
	var liveCalls atomic.Int32
	registry := New(Options{
		Sources:   []Source{{ID: "dsh", Runner: sessionactivity.RunnerDSH, Home: home}},
		CacheRoot: t.TempDir(),
		DSHRecent: func(string, int) ([]sessionstore.Item, error) {
			<-release // a full scan that is still running
			return []sessionstore.Item{{ID: "s-live", UpdatedAt: 5, Size: 1}}, nil
		},
		DSHLive: func(string) (map[string]bool, error) {
			liveCalls.Add(1)
			return map[string]bool{"s-live": true}, nil
		},
	})
	rows, warming, err := registry.ListWarming("dsh", 10)
	if err != nil {
		t.Fatalf("a cold list failed: %v", err)
	}
	if !warming {
		t.Fatal("a cold source did not report warming")
	}
	if len(rows) != 1 || rows[0].ID != "s-live" || !rows[0].Live {
		t.Fatalf("rows = %+v, want the running session", rows)
	}
	if liveCalls.Load() != 1 {
		t.Fatalf("live callback calls = %d, want 1", liveCalls.Load())
	}
	close(release)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows, warming, err = registry.ListWarming("dsh", 10)
		if err == nil && !warming && len(rows) == 1 {
			if !rows[0].Live {
				t.Fatalf("after warming the row lost its live mark: %+v", rows[0])
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the recent row never arrived after the build")
}

// openTurnCodexHome is codexHome with a turn that never ended: the rollout of a
// session whose process was killed mid-turn, which is what a Codex log looks like
// when the answer never came.
func openTurnCodexHome(t *testing.T, home, id, title string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rows := []map[string]any{
		{"timestamp": "2026-01-02T03:04:05.000Z", "type": "session_meta",
			"payload": map[string]any{"id": id, "timestamp": "2026-01-02T03:04:05.000Z", "cwd": "/tmp/" + id}},
		{"timestamp": "2026-01-02T03:04:06.000Z", "type": "event_msg",
			"payload": map[string]any{"type": "task_started", "turn_id": "t1"}},
		{"timestamp": "2026-01-02T03:04:06.100Z", "type": "response_item",
			"payload": map[string]any{"type": "message", "role": "user",
				"content": []map[string]any{{"type": "input_text", "text": "hello"}}}},
		{"timestamp": "2026-01-02T03:04:07.000Z", "type": "event_msg",
			"payload": map[string]any{"type": "thread_name_updated", "thread_name": title}},
	}
	var body strings.Builder
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		body.Write(raw)
		body.WriteString("\n")
	}
	path := filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return home
}

// codexLiveFake declares one Codex home's live set, in place of the process scan.
func codexLiveFake(ids ...string) func(string) (map[string]bool, error) {
	return func(string) (map[string]bool, error) {
		out := make(map[string]bool, len(ids))
		for _, id := range ids {
			out[id] = true
		}
		return out, nil
	}
}

// A turn the log never closed is only "running" while a process is still working
// it. When nothing holds the session the process died with the turn open, and the
// row must say so: reading the open turn as running kept a ten-day-dead session
// in the board's Running bucket, and kept it on the card past the window that
// retires old rows (a live row is exempt from that window).
func TestClosedProcessLeavesAnOpenCodexTurnInterrupted(t *testing.T) {
	home := t.TempDir()
	id := "01a23061-c7b9-7d82-b902-5aa346a9519b"
	openTurnCodexHome(t, home, id, "count slowly")

	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
		CodexLive: codexLiveFake(),
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	row := rows[0]
	if row.Phase != string(sessionactivity.ErrorKind) {
		t.Fatalf("phase = %q, want %q", row.Phase, sessionactivity.ErrorKind)
	}
	if row.Detail != dshconsumers.OutcomeInterrupted {
		t.Fatalf("detail = %q", row.Detail)
	}
	if row.Live {
		t.Fatalf("a session with no process is live: %+v", row)
	}
	if row.Outcome != dshconsumers.OutcomeInterrupted {
		t.Fatalf("outcome = %q, want interrupted", row.Outcome)
	}
}

// The other half of the same rule: an open turn with a process still working it
// stays running. Without this, the fix would call every live turn dead.
func TestOpenCodexTurnWithAWorkingProcessStaysRunning(t *testing.T) {
	home := t.TempDir()
	id := "01a23062-1111-7d82-b902-5aa346a9519b"
	openTurnCodexHome(t, home, id, "count slowly")

	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
		CodexLive: codexLiveFake(id),
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	row := rows[0]
	if row.Phase != string(sessionactivity.Thinking) || !row.Live {
		t.Fatalf("row = %+v, want thinking + live", row)
	}
	if row.Outcome != "running" {
		t.Fatalf("outcome = %q", row.Outcome)
	}
}

// A running Codex turn's phase is read from the last chat row the rollout drew,
// the same way the chat transcript classifies it: a tool call is the tool phase
// and names the tool, an assistant message is responding.
func TestRunningCodexTurnPhaseFollowsTheLastChatRow(t *testing.T) {
	cases := []struct {
		name string
		rows []map[string]any
		kind string
		tool string
	}{
		{
			name: "tool call",
			rows: []map[string]any{{"timestamp": "2026-01-02T03:04:07.000Z", "type": "response_item",
				"payload": map[string]any{"type": "function_call", "name": "shell", "call_id": "c1", "arguments": "{}"}}},
			kind: string(sessionactivity.ToolCalling),
			tool: "shell",
		},
		{
			name: "assistant message",
			rows: []map[string]any{{"timestamp": "2026-01-02T03:04:07.000Z", "type": "response_item",
				"payload": map[string]any{"type": "message", "role": "assistant",
					"content": []map[string]any{{"type": "output_text", "text": "working on it"}}}}},
			kind: string(sessionactivity.Responding),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			id := "01a23065-4444-7d82-b902-5aa346a9519b"
			dir := filepath.Join(home, "sessions", "2026", "01", "02")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			rows := []map[string]any{
				{"timestamp": "2026-01-02T03:04:05.000Z", "type": "session_meta",
					"payload": map[string]any{"id": id, "timestamp": "2026-01-02T03:04:05.000Z", "cwd": "/tmp/" + id}},
				{"timestamp": "2026-01-02T03:04:06.000Z", "type": "event_msg",
					"payload": map[string]any{"type": "task_started", "turn_id": "t1"}},
			}
			rows = append(rows, tc.rows...)
			var body strings.Builder
			for _, row := range rows {
				raw, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				body.Write(raw)
				body.WriteString("\n")
			}
			path := filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl")
			if err := os.WriteFile(path, []byte(body.String()), 0o644); err != nil {
				t.Fatal(err)
			}
			registry := New(Options{
				Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
				CacheRoot: t.TempDir(),
				CodexLive: codexLiveFake(id),
			})
			warmRegistry(t, registry)
			snap, err := registry.Read("codex", id)
			if err != nil {
				t.Fatal(err)
			}
			if string(snap.Kind) != tc.kind || snap.Detail != tc.tool || !snap.Live {
				t.Fatalf("snap = %+v, want kind=%q detail=%q live", snap, tc.kind, tc.tool)
			}
			rowsList, err := registry.List("codex", 10)
			if err != nil || len(rowsList) != 1 {
				t.Fatalf("rows = %+v err=%v", rowsList, err)
			}
			if rowsList[0].Phase != tc.kind {
				t.Fatalf("listing phase = %q, want %q", rowsList[0].Phase, tc.kind)
			}
		})
	}
}

// A probe that cannot answer is not a probe that answered "nothing is running".
// The session keeps the fold's word rather than being called a killed turn on
// evidence nobody collected.
func TestUnansweredCodexLivenessKeepsTheFoldPhase(t *testing.T) {
	home := t.TempDir()
	id := "01a23063-2222-7d82-b902-5aa346a9519b"
	openTurnCodexHome(t, home, id, "count slowly")

	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
		CodexLive: func(string) (map[string]bool, error) {
			return nil, codexsessions.ErrLivenessUnavailable
		},
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	row := rows[0]
	if row.Phase != string(sessionactivity.Thinking) {
		t.Fatalf("phase = %q, want the fold's thinking", row.Phase)
	}
	if row.Detail != "" {
		t.Fatalf("detail = %q, want none", row.Detail)
	}
}

// The card path (Read) must answer the same way as the listing, because a reader
// that opens a row and a chip that counted it must not describe two sessions.
func TestReadAgreesWithTheListingAboutAKilledCodexTurn(t *testing.T) {
	home := t.TempDir()
	id := "01a23064-3333-7d82-b902-5aa346a9519b"
	openTurnCodexHome(t, home, id, "count slowly")

	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
		CodexLive: codexLiveFake(),
	})
	warmRegistry(t, registry)
	snap, err := registry.Read("codex", id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != sessionactivity.ErrorKind || snap.Detail != dshconsumers.OutcomeInterrupted || snap.Live {
		t.Fatalf("snap = %+v, want interrupted and not live", snap)
	}
	if snap.Outcome != dshconsumers.OutcomeInterrupted {
		t.Fatalf("outcome = %q", snap.Outcome)
	}
}

// The peek fold is the scan read: it answers what the fold already holds and
// never syncs a log. RefreshSession is the read that catches up; a scan that
// called it for every row would decode every cold log inside one page.
func TestPeekFoldDoesNotSyncAndRefreshSessionDoes(t *testing.T) {
	home := t.TempDir()
	const id = "s-peek-fold"
	dir := filepath.Join(home, "sessions", "p", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	header := `{"type":"session","version":4,"id":"` + id + `","createdAt":1700000000,"isSeeded":false,"delegationDepth":0}`
	body := header + "\n" + `{"type":"user/message","seq":0,"time":1700000001,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	registry := New(Options{
		Sources:   []Source{{ID: "dsh", Runner: sessionactivity.RunnerDSH, Home: home}},
		CacheRoot: t.TempDir(),
	})
	if _, ok := registry.PeekFold("dsh", id); ok {
		t.Fatal("a peek before any fold answered a record")
	}
	if _, ok := registry.PeekFoldForHome(sessionactivity.RunnerDSH, home, id); ok {
		t.Fatal("PeekFoldForHome answered a record no fold had")
	}
	warmed, err := registry.RefreshSession("dsh", id)
	if err != nil {
		t.Fatal(err)
	}
	if !warmed.CaughtUp {
		t.Fatalf("RefreshSession did not catch up: %+v", warmed)
	}
	peeked, ok := registry.PeekFold("dsh", id)
	if !ok {
		t.Fatal("the peek missed the record the refresh just built")
	}
	if peeked.SessionID != id || peeked.Title != warmed.Title {
		t.Fatalf("peeked = %+v, refreshed = %+v", peeked, warmed)
	}
	if byHome, ok := registry.PeekFoldForHome(sessionactivity.RunnerDSH, home, id); !ok || byHome.SessionID != id {
		t.Fatalf("PeekFoldForHome = %+v ok=%v", byHome, ok)
	}
}

// A background fold request is the fold-trigger a scan makes for a row whose
// record is cold; it lands the record the next peek reads.
func TestRequestFoldWarmsTheRecord(t *testing.T) {
	home := t.TempDir()
	const id = "s-request-fold"
	dir := filepath.Join(home, "sessions", "p", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	header := `{"type":"session","version":4,"id":"` + id + `","createdAt":1700000000,"isSeeded":false,"delegationDepth":0}`
	body := header + "\n" + `{"type":"user/message","seq":0,"time":1700000001,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	registry := New(Options{
		Sources:   []Source{{ID: "dsh", Runner: sessionactivity.RunnerDSH, Home: home}},
		CacheRoot: t.TempDir(),
	})
	registry.RequestFold("dsh", id)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if snap, ok := registry.PeekFold("dsh", id); ok && snap.CaughtUp {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the requested fold never landed a caught-up record")
}

// Without a caller hook the Codex listing reads Codex's own state index: the
// index is the default path now, not something eluc has to supply.
func TestRegistryCodexStateIndexIsTheDefaultListingPath(t *testing.T) {
	home := t.TempDir()
	id := "019dce5b-74dd-7e81-9dff-00000000c0de"
	db, err := sql.Open("sqlite", filepath.Join(home, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE threads (
		id TEXT PRIMARY KEY, rollout_path TEXT NOT NULL, cwd TEXT NOT NULL,
		created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, archived INTEGER NOT NULL DEFAULT 0,
		created_at_ms INTEGER, updated_at_ms INTEGER
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO threads (id, rollout_path, cwd, created_at, updated_at, archived, created_at_ms, updated_at_ms) VALUES (?,?,?,?,?,?,?,?)`,
		id, filepath.Join(home, "sessions", "rollout-"+id+".jsonl"), "/tmp/"+id, 1, 1, 0, 1_000, 1_000,
	); err != nil {
		t.Fatal(err)
	}
	registry := New(Options{
		Sources:   []Source{{ID: "codex", Runner: sessionactivity.RunnerCodex, Home: home}},
		CacheRoot: t.TempDir(),
		CodexLive: codexLiveFake(),
	})
	warmRegistry(t, registry)
	rows, err := registry.List("codex", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("rows = %+v, want the state index row", rows)
	}
}

func TestWithSubscriptionCapabilitiesCarriesActivityEvents(t *testing.T) {
	base := Capabilities{Subscribe: true}
	got := base.WithSubscriptionCapabilities(sessionadapter.SubscriptionCapabilities{Subscribe: true, ActivityEvents: true})
	if !got.Subscribe || !got.ActivityEvents {
		t.Fatalf("overlay lost activity events: %+v", got)
	}
	cleared := base.WithSubscriptionCapabilities(sessionadapter.SubscriptionCapabilities{Subscribe: false})
	if cleared.Subscribe || cleared.ActivityEvents {
		t.Fatalf("overlay did not clear capabilities: %+v", cleared)
	}
}
