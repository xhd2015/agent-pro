package sessiondata

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
)

func TestValidateCompactionRulesAcceptsZeroAndInRange(t *testing.T) {
	for _, rules := range []CompactionRules{
		{},
		{Percent: 0.8},
		{AbsoluteTokens: 60000},
		{Percent: 0.8, AbsoluteTokens: 60000},
		{Percent: 0.01, AbsoluteTokens: 1},
		{Percent: 0.999999},
	} {
		if err := ValidateCompactionRules(rules); err != nil {
			t.Fatalf("rules %+v refused: %v", rules, err)
		}
	}
}

func TestValidateCompactionRulesRefusesOutOfRange(t *testing.T) {
	for _, rules := range []CompactionRules{
		{Percent: -0.1},
		{Percent: 1},
		{Percent: 1.5},
		{Percent: math.NaN()},
		{Percent: math.Inf(1)},
		{Percent: math.Inf(-1)},
		{AbsoluteTokens: -1},
		{Percent: 0.8, AbsoluteTokens: -1},
	} {
		err := ValidateCompactionRules(rules)
		if !errors.Is(err, ErrCompactionRulesInvalid) {
			t.Fatalf("rules %+v: err = %v, want ErrCompactionRulesInvalid", rules, err)
		}
	}
}

func TestCompactionRulesEmpty(t *testing.T) {
	if !(CompactionRules{}).Empty() {
		t.Fatal("zero rules should be empty")
	}
	if (CompactionRules{Percent: 0.8}).Empty() || (CompactionRules{AbsoluteTokens: 60000}).Empty() {
		t.Fatal("a set field must not read as empty")
	}
}

func TestCompactionRulesWireShape(t *testing.T) {
	raw, err := json.Marshal(CompactionRules{Percent: 0.8, AbsoluteTokens: 60000})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"percent":0.8,"absoluteTokens":60000}` {
		t.Fatalf("wire = %s", raw)
	}
	empty, err := json.Marshal(CompactionRules{})
	if err != nil {
		t.Fatal(err)
	}
	if string(empty) != `{}` {
		t.Fatalf("zero wire = %s", empty)
	}
	var decoded CompactionRules
	if err := json.Unmarshal([]byte(`{"percent":0.8}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Percent != 0.8 || decoded.AbsoluteTokens != 0 {
		t.Fatalf("decoded = %+v", decoded)
	}
}
