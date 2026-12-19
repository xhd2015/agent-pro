package adapter

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// TestSkillSupportNamesTheDirectoryDSHReads pins the layout to the runner's own
// knowledge, because the host cannot check it: eluc used to install its skills
// under its own data directory and then judge visibility by comparing that
// directory with ~/.agents/skills, which never asked DSH anything.
func TestSkillSupportNamesTheDirectoryDSHReads(t *testing.T) {
	a := &Adapter{src: sessiondata.Source{ID: "dsh", Runner: "dsh", Home: "/home/u/.dsh"}}
	support := a.SkillSupport()
	if len(support.Roots) != 2 {
		t.Fatalf("roots = %v, want the runner directory and the agents standard", support.Roots)
	}
	if support.Roots[0].Dir != "/home/u/.dsh/agents/skills" {
		t.Fatalf("roots[0] = %q, want the directory DSH itself reads", support.Roots[0].Dir)
	}
	if support.Roots[0].Source != sessiondata.SkillRootRunner {
		t.Fatalf("roots[0].Source = %q, want runner", support.Roots[0].Source)
	}
	if support.Roots[1].Dir != "/home/u/.dsh/.agents/skills" {
		t.Fatalf("roots[1] = %q, want the agents standard under the same home", support.Roots[1].Dir)
	}
	// "$name" is Codex's spelling; promising it for DSH would name a form this
	// runner does not parse.
	if len(support.Prefixes) != 1 || support.Prefixes[0] != "/" {
		t.Fatalf("prefixes = %v, want [/]", support.Prefixes)
	}
}

// TestSkillSupportAnswersNothingWithoutAHome keeps a zero source from claiming a
// root at the filesystem root.
func TestSkillSupportAnswersNothingWithoutAHome(t *testing.T) {
	a := &Adapter{src: sessiondata.Source{ID: "dsh", Runner: "dsh"}}
	if roots := a.SkillSupport().Roots; len(roots) != 0 {
		t.Fatalf("roots = %v, want none for a source with no home", roots)
	}
}
