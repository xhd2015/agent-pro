package adapter

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestSkillSupportHomeIsTheRunnerRoot(t *testing.T) {
	a := &Adapter{src: sessiondata.Source{ID: "codex", Runner: "codex", Home: "/home/u/.codex"}}
	support := a.SkillSupport()
	if len(support.Roots) != 1 {
		t.Fatalf("roots = %v, want one", support.Roots)
	}
	// Source.Home already ends in .codex; joining it again answered
	// ~/.codex/.codex/skills, which nothing reads.
	if support.Roots[0].Dir != "/home/u/.codex/skills" {
		t.Fatalf("roots[0] = %q", support.Roots[0].Dir)
	}
	if len(support.Prefixes) != 2 || support.Prefixes[0] != "$" {
		t.Fatalf("prefixes = %v, want [$ /]", support.Prefixes)
	}
}
