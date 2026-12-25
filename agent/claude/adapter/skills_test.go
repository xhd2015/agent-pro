package adapter

import (
	"path/filepath"
	"testing"
)

func TestClaudeSkillSupportNamesTheConfigHomeSkillsDirectory(t *testing.T) {
	home := t.TempDir()
	a := newTestAdapterAt(t, home, Options{})
	support := a.SkillSupport()
	if len(support.Roots) != 1 {
		t.Fatalf("roots = %+v", support.Roots)
	}
	if want := filepath.Join(home, "skills"); support.Roots[0].Dir != want {
		t.Fatalf("root = %q, want %q", support.Roots[0].Dir, want)
	}
	if len(support.Prefixes) != 1 || support.Prefixes[0] != "/" {
		t.Fatalf("prefixes = %+v", support.Prefixes)
	}
}

func TestClaudeSkillSupportWithoutAHomeHasNoRoots(t *testing.T) {
	var a Adapter
	if roots := a.SkillSupport().Roots; len(roots) != 0 {
		t.Fatalf("roots = %+v", roots)
	}
}
