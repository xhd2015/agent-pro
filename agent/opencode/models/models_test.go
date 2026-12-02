package models

import "testing"

func TestFreeAndPreferredPrefersAnAnonymousOpencodeModel(t *testing.T) {
	// The CLI's catalogue order is not our preference order: the first free id
	// here needs Kilo's key and would 401 in an empty credential directory.
	all := []string{
		"kilo/kilo-auto/free",
		"opencode/claude-sonnet-5",
		"opencode/deepseek-v4.1-flash-free",
		"opencode/flint-40b-free",
		"openrouter/openrouter/free",
	}
	free, selected := FreeAndPreferred(all)
	if selected != "opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("selected = %q, want the first anonymous opencode free model", selected)
	}
	if len(free) != 4 {
		t.Fatalf("free = %v, want the four free ids", free)
	}
}

func TestFreeAndPreferredFallsBackToTheFirstFreeModel(t *testing.T) {
	all := []string{"kilo/kilo-auto/free", "openrouter/openrouter/free"}
	free, selected := FreeAndPreferred(all)
	if selected != "kilo/kilo-auto/free" {
		t.Fatalf("selected = %q, want the first free id when none is anonymous", selected)
	}
	if len(free) != 2 {
		t.Fatalf("free = %v", free)
	}
}

func TestFreeAndPreferredEmptyCatalogue(t *testing.T) {
	free, selected := FreeAndPreferred(nil)
	if len(free) != 0 || selected != "" {
		t.Fatalf("free = %v selected = %q, want empty", free, selected)
	}
}

func TestIsAnonymousFreeIsNarrowerThanIsFree(t *testing.T) {
	tests := []struct {
		model     string
		free      bool
		anonymous bool
	}{
		{"opencode/deepseek-v4.1-flash-free", true, true},
		{"opencode/claude-sonnet-5", false, false},
		{"kilo/baidu/ernie-5.5-flash-preview:free", true, false},
		{"openrouter/nvidia/nemotron-3.5-lightning:free", true, false},
		{"opencode-go/iceman-contributor-free", true, false},
	}
	for _, tc := range tests {
		if got := IsFree(tc.model); got != tc.free {
			t.Errorf("IsFree(%q) = %v, want %v", tc.model, got, tc.free)
		}
		if got := IsAnonymousFree(tc.model); got != tc.anonymous {
			t.Errorf("IsAnonymousFree(%q) = %v, want %v", tc.model, got, tc.anonymous)
		}
	}
}
