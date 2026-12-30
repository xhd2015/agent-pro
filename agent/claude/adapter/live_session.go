package adapter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// liveSession is one Claude CLI process serving all turns of an active session.
//
// The process stays alive after a result. When it is idle (no active turn, no
// queued prompt and no pending control request) for idleTimeout, idleWatch
// closes it. The transcript remains the durable truth; the next turn resumes
// from it with --resume.
type liveSession struct {
	adapter        *Adapter
	sessionID      string
	workspace      string
	model          string
	permissionMode string
	op             *sync.Mutex

	cmd         *exec.Cmd
	stdin       io.WriteCloser
	stderr      *limitedBuffer
	stdinMu     sync.Mutex
	stdinClosed bool
	closing     atomic.Bool

	exited   chan struct{}
	exitOnce sync.Once

	lastEventAt atomic.Int64

	mu     sync.Mutex
	active *turn
	queue  []*turn
	steers []*turn

	controlMu sync.Mutex
	controls  map[string]*pendingControl
	waiters   map[string]chan hostControlResult
	pending   atomic.Int64

	compactionActive bool
}

func (s *liveSession) alive() bool {
	select {
	case <-s.exited:
		return false
	default:
		return true
	}
}

func (s *liveSession) touch() {
	s.lastEventAt.Store(nowMs())
}

func (s *liveSession) activeTurn() *turn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

func (s *liveSession) setActive(t *turn) {
	s.mu.Lock()
	s.active = t
	s.mu.Unlock()
}

func (s *liveSession) clearActive(t *turn) {
	s.mu.Lock()
	if s.active == t {
		s.active = nil
	}
	s.mu.Unlock()
}

func (s *liveSession) idleEligible(now time.Time) bool {
	if s.closing.Load() {
		return false
	}
	s.mu.Lock()
	if s.active != nil || len(s.queue) > 0 || len(s.steers) > 0 {
		s.mu.Unlock()
		return false
	}
	s.mu.Unlock()
	if s.pending.Load() > 0 {
		return false
	}
	last := time.UnixMilli(s.lastEventAt.Load())
	return !now.Before(last.Add(s.adapter.idleTimeout))
}

func (s *liveSession) writeLine(line string) error {
	if !strings.HasSuffix(line, "\n") {
		line += "\n"
	}
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if s.stdinClosed || s.closing.Load() {
		return fmt.Errorf("claude stdin is already closed")
	}
	_, err := io.WriteString(s.stdin, line)
	if err == nil {
		s.touch()
	}
	return err
}

func (s *liveSession) closeStdin() {
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if s.stdinClosed {
		return
	}
	s.stdinClosed = true
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
}

// closeGracefully closes an idle process. It must not be called with an active
// turn. Closing stdin asks Claude Code to exit; the signal/fallback covers a
// process that does not react to EOF.
func (s *liveSession) closeGracefully() {
	s.closing.Store(true)
	s.closeStdin()
	select {
	case <-s.exited:
		return
	case <-time.After(5 * time.Second):
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Signal(os.Interrupt)
	}
	select {
	case <-s.exited:
		return
	case <-time.After(2 * time.Second):
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	select {
	case <-s.exited:
	case <-time.After(2 * time.Second):
	}
}

func (s *liveSession) finish() {
	s.closeStdin()
	s.exitOnce.Do(func() { close(s.exited) })
	s.adapter.mu.Lock()
	if s.adapter.sessions[s.sessionID] == s {
		delete(s.adapter.sessions, s.sessionID)
	}
	s.adapter.mu.Unlock()
}

func (s *liveSession) idleWatch() {
	ticker := time.NewTicker(s.adapter.idleSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.exited:
			return
		case now := <-ticker.C:
			if s.closing.Load() {
				return
			}
			if !s.op.TryLock() {
				continue
			}
			if s.idleEligible(now) {
				s.closeGracefully()
				s.op.Unlock()
				return
			}
			s.op.Unlock()
		}
	}
}

func (s *liveSession) readLoop(stdout io.ReadCloser) {
	defer stdout.Close()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), turnScanMaxLine)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		s.handleLine(line)
	}
	scanErr := scanner.Err()
	s.closeStdin()
	waitErr := s.cmd.Wait()
	if scanErr != nil {
		if t := s.activeTurn(); t == nil || !t.hasResult() {
			if waitErr == nil {
				waitErr = fmt.Errorf("read claude output: %w", scanErr)
			} else {
				waitErr = fmt.Errorf("%v; read claude output: %w", waitErr, scanErr)
			}
		}
	}
	s.handleExit(waitErr)
	s.finish()
}

func (s *liveSession) handleExit(waitErr error) {
	s.mu.Lock()
	active := s.active
	s.active = nil
	queued := append([]*turn(nil), s.queue...)
	s.queue = nil
	steered := append([]*turn(nil), s.steers...)
	s.steers = nil
	s.mu.Unlock()
	for _, t := range append([]*turn{active}, append(steered, queued...)...) {
		if t == nil {
			continue
		}
		t.handleExit(waitErr, s.stderr.String())
		t.finish()
	}
}

func (s *liveSession) handleLine(line []byte) {
	s.touch()
	var env lineEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return
	}
	switch env.Type {
	case "user":
		if t := s.activeTurn(); t != nil {
			t.handleUserLine(line, env)
		}
	case "assistant":
		if t := s.activeTurn(); t != nil {
			t.handleAssistantLine(line)
		}
	case "result":
		s.handleResultLine(line)
	case "control_request":
		s.handleControlRequest(line)
	case "control_response":
		s.handleControlResponseLine(line)
	case "system":
		s.handleSystemLine(line)
	}
}

func (s *liveSession) handleResultLine(line []byte) {
	t := s.activeTurn()
	if t == nil {
		return
	}
	t.handleResultLine(line)
	s.clearActive(t)
	t.finish()
	s.promoteNext()
}

func (s *liveSession) promoteNext() {
	s.mu.Lock()
	var next *turn
	if len(s.steers) > 0 {
		next = s.steers[0]
		s.steers = s.steers[1:]
	} else if len(s.queue) > 0 {
		next = s.queue[0]
		s.queue = s.queue[1:]
	}
	if next != nil {
		s.active = next
	}
	s.mu.Unlock()
	if next == nil {
		return
	}
	s.adapter.mu.Lock()
	s.adapter.turns[s.sessionID] = next
	s.adapter.mu.Unlock()
	s.adapter.emitActivity(s.sessionID)
}

func (a *Adapter) sessionOp(sessionID string) *sync.Mutex {
	a.mu.Lock()
	defer a.mu.Unlock()
	if op := a.sessionOps[sessionID]; op != nil {
		return op
	}
	op := &sync.Mutex{}
	a.sessionOps[sessionID] = op
	return op
}

// launchPermissionMode is the mode a launch and its matching check both use: a
// named mode, or the deployment's default when none was named.
func (a *Adapter) launchPermissionMode(mode string) string {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return a.defaultPermissionMode()
	}
	return mode
}

func (s *liveSession) configMatches(in turnInput) bool {
	model := strings.TrimSpace(in.model)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workspace == in.workspace &&
		(model == "" || s.model == model) &&
		s.permissionMode == s.adapter.launchPermissionMode(in.permissionMode)
}

func (a *Adapter) spawnLiveSession(in turnInput, op *sync.Mutex) (*liveSession, error) {
	args := turnArgs(in, a.launchPermissionMode(in.permissionMode))
	cmd := exec.Command(a.binary(), args...)
	cmd.Dir = in.workspace
	cmd.Env = a.childEnv()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("%w: claude stdin: %v", sessiondata.ErrPromptServiceUnavailable, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("%w: claude stdout: %v", sessiondata.ErrPromptServiceUnavailable, err)
	}
	stderr := &limitedBuffer{limit: 64 << 10}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		_ = stdin.Close()
		return nil, fmt.Errorf("%w: start claude: %v", sessiondata.ErrPromptServiceUnavailable, err)
	}
	s := &liveSession{
		adapter:        a,
		sessionID:      in.sessionID,
		workspace:      in.workspace,
		model:          strings.TrimSpace(in.model),
		permissionMode: a.launchPermissionMode(in.permissionMode),
		op:             op,
		cmd:            cmd,
		stdin:          stdin,
		stderr:         stderr,
		exited:         make(chan struct{}),
		controls:       map[string]*pendingControl{},
		waiters:        map[string]chan hostControlResult{},
	}
	s.touch()
	a.mu.Lock()
	a.sessions[in.sessionID] = s
	a.mu.Unlock()
	go s.readLoop(stdout)
	go s.idleWatch()
	return s, nil
}

func (a *Adapter) ensureLiveSession(in turnInput, op *sync.Mutex) (*liveSession, error) {
	a.mu.Lock()
	s := a.sessions[in.sessionID]
	a.mu.Unlock()
	if s != nil {
		if s.activeTurn() != nil {
			return s, nil
		}
		if s.alive() && !s.closing.Load() && s.configMatches(in) {
			return s, nil
		}
		s.closeGracefully()
		a.mu.Lock()
		if a.sessions[in.sessionID] == s {
			delete(a.sessions, in.sessionID)
		}
		a.mu.Unlock()
	}
	return a.spawnLiveSession(in, op)
}

// Close shuts down every live Claude process owned by this adapter. It is an
// internal lifecycle helper for the server/tests; the normal path is idleWatch.
func (a *Adapter) Close() error {
	a.mu.Lock()
	sessions := make([]*liveSession, 0, len(a.sessions))
	for _, s := range a.sessions {
		sessions = append(sessions, s)
	}
	a.mu.Unlock()
	for _, s := range sessions {
		s.op.Lock()
		s.closeGracefully()
		s.op.Unlock()
	}
	return nil
}

func (a *Adapter) waitForIdleTurn(ctx context.Context, sessionID string) error {
	for {
		a.mu.Lock()
		t := a.turns[sessionID]
		a.mu.Unlock()
		if t == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.done:
		}
	}
}

func (s *liveSession) handleSystemLine(line []byte) {
	var raw struct {
		Type          string `json:"type"`
		Subtype       string `json:"subtype"`
		Status        string `json:"status"`
		CompactResult string `json:"compact_result"`
		UUID          string `json:"uuid"`
	}
	if err := json.Unmarshal(line, &raw); err != nil {
		return
	}
	at := nowMs()
	switch raw.Subtype {
	case "status":
		if raw.Status == "compacting" {
			s.mu.Lock()
			was := s.compactionActive
			s.compactionActive = true
			s.mu.Unlock()
			if !was {
				s.adapter.hub.publish(sessiondata.CompactionStartedEvent{SessionID: s.sessionID, From: s.adapter.src, TurnID: s.activeTurnID(), ItemID: raw.UUID, AtMs: at})
			}
			return
		}
		if raw.Status == "" && raw.CompactResult != "" {
			s.finishCompaction(raw.CompactResult == "success", raw.CompactResult, raw.UUID, at)
		}
	case "compact_boundary":
		s.finishCompaction(true, "", raw.UUID, at)
	}
}

func (s *liveSession) finishCompaction(success bool, reason, itemID string, at int64) {
	s.mu.Lock()
	active := s.compactionActive
	s.compactionActive = false
	s.mu.Unlock()
	if !active {
		return
	}
	if success {
		s.adapter.hub.publish(sessiondata.CompactionCompletedEvent{SessionID: s.sessionID, From: s.adapter.src, TurnID: s.activeTurnID(), ItemID: itemID, AtMs: at})
	} else {
		if reason == "" {
			reason = "compaction failed"
		}
		s.adapter.hub.publish(sessiondata.CompactionFailedEvent{SessionID: s.sessionID, From: s.adapter.src, TurnID: s.activeTurnID(), ItemID: itemID, AtMs: at, Error: reason})
	}
}

func (s *liveSession) activeTurnID() string {
	if t := s.activeTurn(); t != nil {
		return t.messageUUID
	}
	return ""
}
