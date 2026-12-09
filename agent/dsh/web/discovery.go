// Discovery answers "where is dsh web, and what token does it want".
//
// Reachability is decided by the port, never by the listen file: a daemon that
// restarted keeps the port answering while the recorded pid belongs to a
// process that already exited, and a daemon started with --no-auth writes no
// record at all while serving perfectly well. So the file survives only as an
// optional token source, and as a candidate address when the caller expressed
// no port preference (see Client.Discover).
//
// Every answer is cached for a second. Discovery runs many times per request —
// each RPC resolves it, and a board can read a dozen sessions in parallel — so
// an uncached dial would multiply a millisecond by the size of the page.
package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultPort is where `dsh web` listens unless it was told otherwise.
	DefaultPort = 3080
	// ListenFile is the record `dsh web` writes under its DSH home. It carries
	// the launch token while browser authentication is on, and nothing at all
	// under --no-auth.
	ListenFile = "web-listen.json"

	// probeTTL bounds a positive reachability answer. A restart has to become
	// visible quickly, and a burst of reads shares one probe.
	probeTTL = time.Second
	// probeDownTTL bounds a negative answer. Not longer than the positive one:
	// the probe is a millisecond connect, so waiting longer to notice a startup
	// buys nothing and only delays recovery.
	probeDownTTL = time.Second
	// probeTimeout caps one probe. Loopback connect completes in about a
	// millisecond or is refused outright, so this bounds a pathological case
	// rather than waiting for a server's HTTP latency: a busy event loop can
	// take seconds to answer a request while its socket stays connectable, and
	// treating that slowness as absence is what emptied a board.
	probeTimeout = 500 * time.Millisecond
	// tokenTTL bounds how long a token is trusted without asking the file.
	// Expiry does not mean "re-read": it means "stat", and only a changed mtime
	// costs an actual read.
	tokenTTL = time.Minute
)

// ErrNotServing means nothing accepted a connection at the discovered origin.
// It is a statement about the port, not about any record: a listen file that
// exists and a pid that is alive never turn a silent port into a working one.
var ErrNotServing = errors.New("dsh web is not serving")

// NotServingError names the origin that did not answer, so an operator reading
// a log line knows which port to start (or to change in settings).
type NotServingError struct {
	Origin string
}

func (e *NotServingError) Error() string {
	return "DSH web is not serving at " + e.Origin + "; start it with: dsh web"
}

func (e *NotServingError) Unwrap() error { return ErrNotServing }

// NormalizePort clamps a stored port into a range that can be dialled. A
// corrupt setting must not take the whole discovery path down, so every bad
// value falls back to the default instead of erroring.
func NormalizePort(port int) int {
	if port < 1 || port > 65535 {
		return DefaultPort
	}
	return port
}

// OriginForPort is the loopback origin discovery dials for a given port.
func OriginForPort(port int) string {
	return "http://127.0.0.1:" + strconv.Itoa(NormalizePort(port))
}

// PortAnswers reports whether something accepts a TCP connection at the
// origin's host:port.
//
// This is a liveness rule, not a health check: the backend is alive when its
// port answers, whatever any process wrote in a pid field. It takes a URL
// rather than a port because a caller may hold a record naming a host or a
// scheme, and the dial has to go to the address the reader would.
func PortAnswers(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	target := u.Host
	if u.Port() == "" {
		port := "80"
		if u.Scheme == "https" {
			port = "443"
		}
		target = net.JoinHostPort(u.Hostname(), port)
	}
	conn, err := net.DialTimeout("tcp", target, probeTimeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

type probeEntry struct {
	ok bool
	at time.Time
}

var (
	probeMu     sync.Mutex
	probeCache  = map[string]probeEntry{}
	probeFlight = map[string]*probeCall{}
)

type probeCall struct {
	done chan struct{}
	ok   bool
}

// ProbeOrigin reports whether the origin is reachable, sharing one answer
// across concurrent callers for a second.
//
// This is a TCP connect, not an HTTP request, on purpose. The question is "is
// the daemon there"; asking it with a request couples the answer to the
// daemon's response latency, and a busy daemon (a reload, a large session
// list, a cold registry) answers slowly while staying perfectly reachable. A
// connect either completes in a millisecond or is refused.
func ProbeOrigin(origin string) bool {
	now := time.Now()
	probeMu.Lock()
	if hit, ok := probeCache[origin]; ok {
		ttl := probeTTL
		if !hit.ok {
			ttl = probeDownTTL
		}
		if now.Sub(hit.at) < ttl {
			probeMu.Unlock()
			return hit.ok
		}
	}
	if call, ok := probeFlight[origin]; ok {
		probeMu.Unlock()
		<-call.done
		return call.ok
	}
	call := &probeCall{done: make(chan struct{})}
	probeFlight[origin] = call
	probeMu.Unlock()

	ok := PortAnswers(origin)

	probeMu.Lock()
	call.ok = ok
	probeCache[origin] = probeEntry{ok: ok, at: now}
	delete(probeFlight, origin)
	probeMu.Unlock()
	close(call.done)
	return ok
}

// ResetDiscovery drops every cached reachability verdict and token. Callers
// that change the endpoint at runtime (a saved setting, a launch override) and
// tests that start a stand-in daemon use it so the new fact is believed at
// once.
func ResetDiscovery() {
	probeMu.Lock()
	probeCache = map[string]probeEntry{}
	probeMu.Unlock()

	tokenMu.Lock()
	tokenCache = map[string]tokenEntry{}
	tokenMu.Unlock()
}

type tokenEntry struct {
	token string
	// mtime is the listen file's stamp when token was last read. A stat that
	// matches it means the file did not change and the token stands.
	mtime     int64
	size      int64
	checkedAt time.Time
}

var (
	tokenMu    sync.Mutex
	tokenCache = map[string]tokenEntry{}
)

// ListenToken returns the token recorded by `dsh web` in one DSH home, or ""
// when there is none. home must be a resolved directory: this package does not
// know a consumer's settings or launch overrides, so it never guesses one from
// an empty string.
//
// The result is cached for a minute. Expiry only triggers a stat: an unchanged
// mtime keeps the cached token without reading the file, and a read that fails
// (deleted file, half-written JSON) keeps the previous token rather than
// dropping to empty — a token that worked a second ago is better than no token
// at all, and every caller already tolerates an empty one.
func ListenToken(home string) string {
	dir := strings.TrimSpace(home)
	if dir == "" {
		return ""
	}
	path := filepath.Join(dir, ListenFile)

	tokenMu.Lock()
	cached, hasCached := tokenCache[path]
	if hasCached && time.Since(cached.checkedAt) < tokenTTL {
		tokenMu.Unlock()
		return cached.token
	}
	tokenMu.Unlock()

	now := time.Now()
	info, statErr := os.Stat(path)
	if statErr != nil {
		// Gone or unreadable: keep whatever we had.
		tokenMu.Lock()
		next := tokenEntry{checkedAt: now}
		if hasCached {
			next = tokenEntry{token: cached.token, mtime: cached.mtime, size: cached.size, checkedAt: now}
		}
		tokenCache[path] = next
		tokenMu.Unlock()
		return next.token
	}

	if hasCached && info.ModTime().UnixNano() == cached.mtime && info.Size() == cached.size {
		tokenMu.Lock()
		tokenCache[path] = tokenEntry{token: cached.token, mtime: cached.mtime, size: cached.size, checkedAt: now}
		tokenMu.Unlock()
		return cached.token
	}

	// The file moved: this is the one case that costs a read.
	token, valid := readToken(path)
	if !valid {
		// Corrupt mid-write: hold the previous token and try again next minute.
		tokenMu.Lock()
		next := tokenEntry{checkedAt: now}
		if hasCached {
			next = tokenEntry{token: cached.token, mtime: cached.mtime, size: cached.size, checkedAt: now}
		}
		tokenCache[path] = next
		tokenMu.Unlock()
		return next.token
	}

	tokenMu.Lock()
	tokenCache[path] = tokenEntry{
		token:     token,
		mtime:     info.ModTime().UnixNano(),
		size:      info.Size(),
		checkedAt: now,
	}
	tokenMu.Unlock()
	return token
}

// readToken reads one record and reports whether it was a valid record. An
// absent file is not a valid record: it means "no token", which is different
// from "a token I could not parse" (the cache keeps the old one for that).
func readToken(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	var rec Listen
	if err := json.Unmarshal(data, &rec); err != nil {
		return "", false
	}
	return strings.TrimSpace(rec.Token), true
}

// ReadRecord reads the listen record uncached. Discovery does not need it —
// the port decides whether the daemon is there — but an operator-facing check
// does: it reports the port the daemon itself recorded next to the configured
// one. A missing or corrupt record is an error here; callers that only want a
// token use ListenToken, which treats both as "no token".
func ReadRecord(home string) (Listen, error) {
	dir := strings.TrimSpace(home)
	if dir == "" {
		return Listen{}, fmt.Errorf("DSH home is required to read the listen record")
	}
	data, err := os.ReadFile(filepath.Join(dir, ListenFile))
	if err != nil {
		return Listen{}, err
	}
	var rec Listen
	if err := json.Unmarshal(data, &rec); err != nil {
		return Listen{}, fmt.Errorf("invalid DSH web listen record: %w", err)
	}
	return Listen{Origin: strings.TrimSpace(rec.Origin), Token: strings.TrimSpace(rec.Token)}, nil
}

// resolveHome answers where this background process should read the record
// from: an explicit Client.Home, then DSH_HOME, then ~/.dsh.
func resolveHome(explicit string) (string, error) {
	if home := strings.TrimSpace(explicit); home != "" {
		return home, nil
	}
	if home := strings.TrimSpace(os.Getenv("DSH_HOME")); home != "" {
		return home, nil
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(userHome, ".dsh"), nil
}

// validOrigin checks an origin before it becomes a request target: absolute
// http(s), a host, and no embedded credential (a token in the URL would be
// echoed back by every transport error).
func validOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil
}

// nextCandidate answers the origin to try after the default one stayed silent,
// or "" when there is nothing else to try.
//
// An explicit port is a statement ("the daemon is there"), so a silent port is
// final. Only the no-preference case (port 0) may consult the daemon's own
// record, and then only as one more address to dial: the record never decides
// on its own that the daemon is up.
func nextCandidate(port int, primary, recorded string) string {
	if port != 0 || recorded == "" || recorded == primary {
		return ""
	}
	return recorded
}
