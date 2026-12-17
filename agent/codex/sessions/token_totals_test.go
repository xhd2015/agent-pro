package sessions

import "testing"

// Codex's total_token_usage is a running total per token_count row, not a
// per-response delta: summing the rows would multiply the session by its turns.
func TestSumTokenCountsUsesTheNewestCumulativeTotal(t *testing.T) {
	lines := []string{
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"output_tokens":10,"total_tokens":110}}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300,"output_tokens":40,"total_tokens":340}}}}`,
	}
	in, out := sumTokenCounts(lines)
	if in != 300 || out != 40 {
		t.Fatalf("totals = (%d, %d), want the newest cumulative (300, 40)", in, out)
	}
}

// A token_count row with no info carries no totals and must not erase one that
// earlier rows reported.
func TestSumTokenCountsIgnoresRowsWithoutInfo(t *testing.T) {
	lines := []string{
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":300,"output_tokens":40,"total_tokens":340}}}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":null}}`,
	}
	in, out := sumTokenCounts(lines)
	if in != 300 || out != 40 {
		t.Fatalf("totals = (%d, %d)", in, out)
	}
}
