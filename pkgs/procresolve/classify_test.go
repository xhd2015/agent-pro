package procresolve

import "testing"

func TestIsCodexRunner(t *testing.T) {
	t.Parallel()
	cases := []struct {
		cmd  string
		want bool
	}{
		{"/usr/local/bin/codex", true},
		{"codex resume abc", true},
		{"/usr/local/bin/grok", false},
		{"/bin/bash", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsCodexRunner(tc.cmd); got != tc.want {
			t.Fatalf("IsCodexRunner(%q)=%v want %v", tc.cmd, got, tc.want)
		}
	}
}

// A dsh-go server holds session write leases just like the dsh one, so both of
// its shapes have to be recognized: the binary, and the eluc subcommand that
// starts it. A process that only serves the board must not be.
func TestIsDSHWriter(t *testing.T) {
	t.Parallel()
	cases := []struct {
		cmd  string
		want bool
	}{
		{"/usr/local/bin/dsh web --port 3080", true},
		{"dsh resume abc", true},
		{"/Users/xhd2015/.local/bin/dsh-go serve --port 8300", true},
		{"/Users/xhd2015/.local/bin/eluc integration dsh-go --port 8300 --data-dir /Users/xhd2015/.dsh-go", true},
		{"node --max-old-space-size=8192 --import tsx/esm apps/cli/src/bin.ts web --port 3080", true},
		// Serving the board is not writing a session: a reader that opened a
		// session log must never make an open turn look alive.
		{"/Users/xhd2015/.local/bin/eluc serve --port 8422", false},
		{"/Users/xhd2015/.local/bin/eluc integration codex --port 8301", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsDSHWriter(tc.cmd); got != tc.want {
			t.Fatalf("IsDSHWriter(%q)=%v want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestFindAncestorCodex(t *testing.T) {
	t.Parallel()
	procs := []Proc{
		{PID: 1, PPID: 0, Cmd: "/sbin/launchd"},
		{PID: 100, PPID: 1, Cmd: "/usr/local/bin/codex"},
		{PID: 200, PPID: 100, Cmd: "/bin/bash"},
		{PID: 300, PPID: 200, Cmd: "/usr/local/bin/agent-pro"},
		{PID: 400, PPID: 1, Cmd: "/usr/local/bin/grok"},
		{PID: 500, PPID: 400, Cmd: "/usr/local/bin/agent-pro"},
	}
	opts := Options{
		ListProcs: func() []Proc { return procs },
	}
	anc, ok := FindAncestorCodex(300, opts)
	if !ok || anc.PID != 100 {
		t.Fatalf("FindAncestorCodex(300)=(%+v,%v) want pid 100", anc, ok)
	}
	if _, ok := FindAncestorCodex(500, opts); ok {
		t.Fatalf("FindAncestorCodex on grok chain must miss")
	}
}
