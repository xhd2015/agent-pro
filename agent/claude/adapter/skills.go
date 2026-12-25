package adapter

import (
	"path/filepath"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SkillSupport is where this Claude Code home loads skills from: the
// configured config home's own skills directory. Personal skills live under
// the config home's skills directory and are invoked as /<name>; the
// project-local .claude/skills tree belongs to a workspace, not to one
// source's home, and is deliberately not listed here.
func (a *Adapter) SkillSupport() sessionadapter.SkillSupport {
	home := strings.TrimSpace(a.src.Home)
	roots := make([]sessiondata.SkillRoot, 0, 1)
	if home != "" && filepath.Clean(home) != "." {
		roots = append(roots, sessiondata.SkillRoot{
			Dir:        filepath.Join(filepath.Clean(home), "skills"),
			Source:     sessiondata.SkillRootRunner,
			Precedence: 0,
		})
	}
	return sessionadapter.SkillSupport{Roots: roots, Prefixes: []string{"/"}}
}
