package sessionadapter

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// undeclaredAdapter is a runner that says nothing about skills. It is the case
// that matters: the answer must be "cannot find it", never a guessed directory.
type undeclaredAdapter struct{ plainAdapter }

func TestSkillSupportOfUndeclaredRunnerFindsNothing(t *testing.T) {
	support := SkillSupportOf(&undeclaredAdapter{})
	if len(support.Roots) != 0 {
		t.Fatalf("an undeclared runner answered roots %v; a guessed directory is how a\n"+
			"prompt loses its read path for a skill the agent cannot load", support.Roots)
	}
	if len(support.Prefixes) != 1 || support.Prefixes[0] != "/" {
		t.Fatalf("prefixes = %v, want [/]", support.Prefixes)
	}
}

// declaringAdapter is one runner's own answer.
type declaringAdapter struct {
	plainAdapter
	support SkillSupport
}

func (a *declaringAdapter) SkillSupport() SkillSupport { return a.support }

func TestSkillSupportOfNormalizesTheAdapterAnswer(t *testing.T) {
	adapter := &declaringAdapter{support: SkillSupport{
		Roots: []sessiondata.SkillRoot{
			{Dir: "/home/u/.agents/skills", Source: sessiondata.SkillRootAgents, Precedence: 1},
			{Dir: "", Source: sessiondata.SkillRootRunner, Precedence: 0},
			{Dir: "/home/u/agents/skills", Source: sessiondata.SkillRootRunner, Precedence: 0},
		},
		Prefixes: []string{"$", " ", "$", "/"},
	}}
	support := SkillSupportOf(adapter)
	if len(support.Roots) != 2 {
		t.Fatalf("roots = %v, want the empty directory dropped", support.Roots)
	}
	// Precedence decides order, so the runner's own directory is read first.
	if support.Roots[0].Dir != "/home/u/agents/skills" {
		t.Fatalf("roots[0] = %q, want the runner root first", support.Roots[0].Dir)
	}
	// A blank prefix would make every space a gesture.
	if len(support.Prefixes) != 2 || support.Prefixes[0] != "$" || support.Prefixes[1] != "/" {
		t.Fatalf("prefixes = %v, want [$ /]", support.Prefixes)
	}
}

// homeSkillFactory answers one adapter per source, deriving its layout from the
// source's own home.
type homeSkillFactory struct{}

func (homeSkillFactory) Kind() string { return "dsh" }

func (homeSkillFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &declaringAdapter{plainAdapter: plainAdapter{src: src}, support: SkillSupport{
		Roots:    []sessiondata.SkillRoot{{Dir: src.Home + "/agents/skills", Source: sessiondata.SkillRootRunner}},
		Prefixes: []string{"/"},
	}}, nil
}

func TestRegistrySkillSupportAnswersPerSource(t *testing.T) {
	// Two sources of one runner kind, each with its own home: the answer is the
	// source's, so a per-kind table would answer one of them wrongly.
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "dsh@/home/u/.dsh", Runner: "dsh", Home: "/home/u/.dsh"},
			{ID: "dsh@/home/u/elsewhere", Runner: "dsh", Home: "/home/u/elsewhere"},
		},
		Factories: []Factory{homeSkillFactory{}},
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	first, err := registry.SkillSupport("dsh@/home/u/.dsh")
	if err != nil {
		t.Fatalf("first source: %v", err)
	}
	second, err := registry.SkillSupport("dsh@/home/u/elsewhere")
	if err != nil {
		t.Fatalf("second source: %v", err)
	}
	if first.Roots[0].Dir == second.Roots[0].Dir {
		t.Fatalf("both sources answered %q; the home did not reach the answer", first.Roots[0].Dir)
	}
	if _, err := registry.SkillSupport("nope"); err == nil {
		t.Fatal("an unknown source answered a layout instead of refusing")
	}
}
