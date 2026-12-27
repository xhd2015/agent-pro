package web

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// countingDaemon is a stand-in for `dsh web`: it accepts TCP connections and
// counts them. Reachability is a connect, so this is exactly what the probe
// exercises — no HTTP involved.
type countingDaemon struct {
	listener net.Listener
	hits     atomic.Int64
	busy     bool
	held     []net.Conn
}

// newCountingDaemon starts a daemon that accepts and closes at once.
func newCountingDaemon(t *testing.T) *countingDaemon {
	return newDaemon(t, false)
}

// newBusyDaemon starts one that accepts and then says nothing, which is what a
// daemon with a stalled event loop looks like from outside: the socket is
// perfectly connectable while no reply ever arrives.
func newBusyDaemon(t *testing.T) *countingDaemon {
	return newDaemon(t, true)
}

func newDaemon(t *testing.T, busy bool) *countingDaemon {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := &countingDaemon{listener: listener, busy: busy}
	t.Cleanup(func() {
		listener.Close()
		for _, conn := range d.held {
			conn.Close()
		}
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			d.hits.Add(1)
			if !busy {
				conn.Close()
				continue
			}
			// Hold it open until the test ends: a slow daemon is not a closed one.
			d.held = append(d.held, conn)
		}
	}()
	return d
}

// port returns the loopback port the stand-in listens on.
func (d *countingDaemon) port(t *testing.T) int {
	t.Helper()
	return d.listener.Addr().(*net.TCPAddr).Port
}

// waitHits waits for the fake daemon to have accepted want connections. The
// connect completes as soon as the kernel queues it, before the accept loop
// runs, so a count read right after a probe can still be zero.
func (d *countingDaemon) waitHits(t *testing.T, want int64) int64 {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := d.hits.Load(); got >= want {
			return got
		}
		time.Sleep(2 * time.Millisecond)
	}
	return d.hits.Load()
}

// isolatedHome points discovery at an empty DSH home for the rest of the test,
// so a record left in the real ~/.dsh can never answer for it.
func isolatedHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DSH_HOME", dir)
	ResetDiscovery()
	t.Cleanup(ResetDiscovery)
	return dir
}

func TestNormalizePort(t *testing.T) {
	cases := []struct {
		in, want int
	}{
		{0, DefaultPort}, {-1, DefaultPort}, {65536, DefaultPort},
		{1, 1}, {3080, 3080}, {65535, 65535},
	}
	for _, c := range cases {
		if got := NormalizePort(c.in); got != c.want {
			t.Errorf("NormalizePort(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestOriginForPort(t *testing.T) {
	if got := OriginForPort(3080); got != "http://127.0.0.1:3080" {
		t.Fatalf("OriginForPort(3080) = %q", got)
	}
	if got := OriginForPort(0); got != "http://127.0.0.1:3080" {
		t.Fatalf("OriginForPort(0) must name the default port, got %q", got)
	}
}

// The whole point of the change: a daemon that writes no record (dsh web
// --no-auth) is serving, and the port says so.
func TestDiscoverUsesThePortNotTheFile(t *testing.T) {
	home := isolatedHome(t)
	daemon := newCountingDaemon(t)

	rec, err := Client{Port: daemon.port(t), Home: home}.Discover()
	if err != nil {
		t.Fatalf("a daemon without a record is still a daemon: %v", err)
	}
	if rec.Origin != OriginForPort(daemon.port(t)) {
		t.Fatalf("origin = %q", rec.Origin)
	}
	if rec.Token != "" {
		t.Fatalf("no record means no token, got %q", rec.Token)
	}
}

func TestDiscoverReportsAQuietPort(t *testing.T) {
	home := isolatedHome(t)
	dir := filepath.Join(home, ListenFile)
	// A record naming a live pid must not rescue a silent port: a restarted
	// daemon leaves exactly this file behind.
	writeTokenFile(t, dir, "stale-token")

	_, err := Client{Port: 1, Home: home}.Discover()
	if !errors.Is(err, ErrNotServing) {
		t.Fatalf("a silent port must be a not-serving error: %v", err)
	}
	var notServing *NotServingError
	if !errors.As(err, &notServing) || notServing.Origin != OriginForPort(1) {
		t.Fatalf("the error must name the origin it dialled: %v", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "start it with: dsh web") {
		t.Fatalf("the error must tell the operator what to run: %q", msg)
	}
}

// A pinned origin is the operator's statement; discovery must not dial first.
func TestDiscoverTrustsAPinnedOrigin(t *testing.T) {
	isolatedHome(t)
	rec, err := Client{Origin: "http://127.0.0.1:9"}.Discover()
	if err != nil {
		t.Fatalf("a pinned origin must not be probed: %v", err)
	}
	if rec.Origin != "http://127.0.0.1:9" {
		t.Fatalf("origin = %q", rec.Origin)
	}
}

func TestDiscoverRejectsAnInvalidPinnedOrigin(t *testing.T) {
	isolatedHome(t)
	for _, origin := range []string{"127.0.0.1:3080", "ftp://127.0.0.1:3080", "http://user:pw@127.0.0.1:3080"} {
		if _, err := (Client{Origin: origin}).Discover(); err == nil {
			t.Fatalf("origin %q must be rejected", origin)
		}
	}
}

// An explicit port is "this port and no other": the record must not redirect
// discovery to a port the caller did not ask for.
func TestDiscoverDoesNotFallBackWhenAPortIsExplicit(t *testing.T) {
	home := isolatedHome(t)
	daemon := newCountingDaemon(t)
	writeOriginFile(t, filepath.Join(home, ListenFile), OriginForPort(daemon.port(t)))

	_, err := Client{Port: 1, Home: home}.Discover()
	if !errors.Is(err, ErrNotServing) {
		t.Fatalf("an explicit silent port must fail, got %v", err)
	}
	if got := daemon.waitHits(t, 0); got != 0 {
		t.Fatalf("the recorded origin was dialled (%d hits) despite an explicit port", got)
	}
}

// The no-preference contract, asserted directly because a developer machine
// usually has something on 3080: port 0 consults the record as one more
// candidate after the default, and nothing else does.
func TestNextCandidate(t *testing.T) {
	recorded := "http://127.0.0.1:4000"
	if got := nextCandidate(0, OriginForPort(0), recorded); got != recorded {
		t.Fatalf("port 0 should fall back to the recorded origin, got %q", got)
	}
	if got := nextCandidate(3080, OriginForPort(3080), recorded); got != "" {
		t.Fatalf("an explicit port must not fall back, got %q", got)
	}
	if got := nextCandidate(0, OriginForPort(0), ""); got != "" {
		t.Fatalf("no record means no candidate, got %q", got)
	}
	if got := nextCandidate(0, OriginForPort(0), OriginForPort(0)); got != "" {
		t.Fatalf("a record naming the default port adds nothing, got %q", got)
	}
}

func TestProbeCachesTheAnswer(t *testing.T) {
	daemon := newCountingDaemon(t)
	origin := OriginForPort(daemon.port(t))
	ResetDiscovery()
	t.Cleanup(ResetDiscovery)

	for i := 0; i < 10; i++ {
		if !ProbeOrigin(origin) {
			t.Fatal("the stand-in answers")
		}
	}
	if got := daemon.waitHits(t, 1); got != 1 {
		t.Fatalf("probes = %d, want 1 while the positive answer is fresh", got)
	}

	// Once the window closes, the next question costs one more probe.
	ResetDiscovery()
	if !ProbeOrigin(origin) {
		t.Fatal("still answers")
	}
	if got := daemon.waitHits(t, 2); got != 2 {
		t.Fatalf("probes = %d, want 2 after the cache reset", got)
	}
}

func TestProbeCachesAFailure(t *testing.T) {
	origin := OriginForPort(1)
	ResetDiscovery()
	t.Cleanup(ResetDiscovery)
	for i := 0; i < 5; i++ {
		if ProbeOrigin(origin) {
			t.Fatal("port 1 should not answer")
		}
	}
	// A missing daemon is re-checked at least as often as a live one: the probe
	// is a millisecond connect, so waiting longer to notice a startup bought
	// nothing and only delayed recovery.
	if probeDownTTL > probeTTL {
		t.Fatalf("the negative TTL (%s) should not exceed the positive one (%s)", probeDownTTL, probeTTL)
	}
}

func TestNewProbeUsesInjectedAnswerAndReset(t *testing.T) {
	var calls int
	probe := NewProbe(func(string) bool {
		calls++
		return true
	})
	origin := OriginForPort(1)
	for i := 0; i < 5; i++ {
		if !probe.ProbeOrigin(origin) {
			t.Fatal("injected answer says reachable")
		}
	}
	if calls != 1 {
		t.Fatalf("probes = %d, want 1 while the answer is fresh", calls)
	}
	probe.Reset()
	if !probe.ProbeOrigin(origin) {
		t.Fatal("still reachable")
	}
	if calls != 2 {
		t.Fatalf("probes = %d, want 2 after reset", calls)
	}
}

// A daemon whose event loop is stalled still holds a listening socket. That is
// the case that emptied a board: reachable, merely slow.
func TestDiscoverAcceptsABusyDaemon(t *testing.T) {
	home := isolatedHome(t)
	daemon := newBusyDaemon(t)

	rec, err := Client{Port: daemon.port(t), Home: home}.Discover()
	if err != nil {
		t.Fatalf("a slow daemon is still a daemon: %v", err)
	}
	if rec.Origin != OriginForPort(daemon.port(t)) {
		t.Fatalf("origin = %q", rec.Origin)
	}
}

func TestListenTokenKeepsTheCachedValue(t *testing.T) {
	dir := isolatedHome(t)
	path := filepath.Join(dir, ListenFile)
	writeTokenFile(t, path, "first")

	if got := ListenToken(dir); got != "first" {
		t.Fatalf("token = %q", got)
	}

	// Deleting the file must not drop the token we already have.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	expireTokenCache()
	if got := ListenToken(dir); got != "first" {
		t.Fatalf("a deleted file must keep the cached token, got %q", got)
	}

	// Corrupt JSON must not drop it either.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	expireTokenCache()
	if got := ListenToken(dir); got != "first" {
		t.Fatalf("corrupt json must keep the cached token, got %q", got)
	}
}

func TestListenTokenFollowsAChangedFile(t *testing.T) {
	dir := isolatedHome(t)
	path := filepath.Join(dir, ListenFile)
	writeTokenFile(t, path, "first")
	if got := ListenToken(dir); got != "first" {
		t.Fatalf("token = %q", got)
	}

	// Same stamp: the cached value stands without a read.
	expireTokenCache()
	if got := ListenToken(dir); got != "first" {
		t.Fatalf("an unchanged file must keep the token, got %q", got)
	}

	// A newer mtime is the one signal that triggers a real read.
	writeTokenFile(t, path, "second")
	expireTokenCache()
	if got := ListenToken(dir); got != "second" {
		t.Fatalf("a changed file must be re-read, got %q", got)
	}
}

func TestListenTokenIsEmptyWithoutAFile(t *testing.T) {
	dir := isolatedHome(t)
	if got := ListenToken(dir); got != "" {
		t.Fatalf("token = %q, want empty", got)
	}
}

// An unresolved home is not "~/.dsh": this package cannot know a consumer's
// settings or launch overrides, so an empty dir must answer "no token" rather
// than read some other daemon's credential.
func TestListenTokenNeedsAResolvedHome(t *testing.T) {
	isolatedHome(t)
	if got := ListenToken(""); got != "" {
		t.Fatalf("token = %q, want empty for an unresolved home", got)
	}
}

func TestReadRecord(t *testing.T) {
	dir := isolatedHome(t)
	path := filepath.Join(dir, ListenFile)
	writeOriginFile(t, path, "http://127.0.0.1:4000")

	rec, err := ReadRecord(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Origin != "http://127.0.0.1:4000" || rec.Token != "tok" {
		t.Fatalf("record = %+v", rec)
	}

	if _, err := ReadRecord(""); err == nil {
		t.Fatal("an unresolved home has no record to read")
	}
}

// expireTokenCache ages the cached entry past the TTL, so the next call
// revalidates without waiting a real minute.
func expireTokenCache() {
	tokenMu.Lock()
	for path, entry := range tokenCache {
		entry.checkedAt = time.Now().Add(-tokenTTL - time.Second)
		tokenCache[path] = entry
	}
	tokenMu.Unlock()
}

func writeTokenFile(t *testing.T, path, token string) {
	t.Helper()
	writeFile(t, path, `{"pid":1234,"origin":"http://127.0.0.1:3080","token":"`+token+`"}`)
}

func writeOriginFile(t *testing.T, path, origin string) {
	t.Helper()
	writeFile(t, path, `{"pid":1234,"origin":"`+origin+`","token":"tok"}`)
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// Space the stamps out so a rewrite is always a visible change.
	if info, err := os.Stat(path); err == nil {
		next := info.ModTime().Add(time.Second)
		_ = os.Chtimes(path, next, next)
	}
}
