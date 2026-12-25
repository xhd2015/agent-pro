package sessionusage

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestValidateQueryRange(t *testing.T) {
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.Local)
	before := at.Add(-time.Hour)

	for _, tc := range []struct {
		name string
		q    Query
		ok   bool
	}{
		{"zero both is all time", Query{}, true},
		{"zero from is unbounded start", Query{To: at}, true},
		{"zero to is unbounded end", Query{From: at}, true},
		{"ordered range", Query{From: before, To: at}, true},
		{"equal instants are a valid empty window", Query{From: at, To: at}, true},
		{"to before from is invalid", Query{From: at, To: before}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateQuery(tc.q)
			if tc.ok && err != nil {
				t.Fatalf("ValidateQuery(%+v) = %v, want nil", tc.q, err)
			}
			if !tc.ok {
				if err == nil {
					t.Fatalf("ValidateQuery(%+v) = nil, want ErrUsageQueryRange", tc.q)
				}
				if !errors.Is(err, ErrUsageQueryRange) {
					t.Fatalf("ValidateQuery(%+v) = %v, want wrapped ErrUsageQueryRange", tc.q, err)
				}
			}
		})
	}
}

func TestQueryContainsBounds(t *testing.T) {
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.Local)
	before := at.Add(-time.Hour)
	after := at.Add(time.Hour)

	if !(Query{}).Contains(at) {
		t.Fatal("zero query excluded a call")
	}
	q := Query{From: at, To: after}
	if !q.Contains(at) {
		t.Fatal("From is inclusive; a call at From was excluded")
	}
	if q.Contains(after) {
		t.Fatal("To is exclusive; a call at To was included")
	}
	if q.Contains(before) {
		t.Fatal("a call before From was included")
	}
	// The same instants in another zone are the same instants.
	if !q.Contains(at.In(time.FixedZone("UTC", 0))) {
		t.Fatal("Contains compared zones instead of instants")
	}
	if !(Query{To: after}).Contains(before) {
		t.Fatal("zero From must not exclude an earlier call")
	}
	if !(Query{From: before}).Contains(after) {
		t.Fatal("zero To must not exclude a later call")
	}
}

func TestSortCallsOrder(t *testing.T) {
	t1 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	calls := []Call{
		{At: t2, SessionID: "session-a", Provider: "p1", Model: "m1"},
		{At: t1, SessionID: "session-b", Provider: "p1", Model: "m1"},
		{At: t1, SessionID: "session-a", Provider: "p2", Model: "m1"},
		{At: t1, SessionID: "session-a", Provider: "p1", Model: "m2"},
		{At: t1, SessionID: "session-a", Provider: "p1", Model: "m1"},
	}
	SortCalls(calls)
	want := []string{
		"t1/session-a/p1/m1",
		"t1/session-a/p1/m2",
		"t1/session-a/p2/m1",
		"t1/session-b/p1/m1",
		"t2/session-a/p1/m1",
	}
	got := make([]string, 0, len(calls))
	for _, c := range calls {
		ts := "t1"
		if c.At.Equal(t2) {
			ts = "t2"
		}
		got = append(got, ts+"/"+c.SessionID+"/"+c.Provider+"/"+c.Model)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

// The neutral usage package stays a pure data package: no other agent-pro
// package (and no third-party module) may become an import.
func TestSessionUsageImportsOnlyStdlib(t *testing.T) {
	cmd := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, ".")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("go list unavailable: %v (%s)", err, out)
	}
	for _, dep := range strings.Split(string(out), "\n") {
		dep = strings.TrimSpace(dep)
		if dep == "" {
			continue
		}
		first := dep
		if i := strings.Index(dep, "/"); i >= 0 {
			first = dep[:i]
		}
		if strings.Contains(first, ".") {
			t.Fatalf("agent/sessionusage imports %q; the neutral usage package must stay stdlib-only", dep)
		}
	}
}
