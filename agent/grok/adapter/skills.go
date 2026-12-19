package adapter

import (
	"path/filepath"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SkillSupport is where Grok loads skills from.
//
// Grok keeps them at the home's skills directory and, like the other runners,
// also reads the open agent-skills standard, so a skill installed either way is
// found without a read path. Only "/" opens a gesture: "$name" is Codex's
// spelling, and offering it here would be the host promising a form this runner
// does not parse.
func (a *Adapter) SkillSupport() sessionadapter.SkillSupport {
	home := filepath.Clean(a.src.Home)
	roots := make([]sessiondata.SkillRoot, 0, 2)
	if home != "" && home != "." {
		roots = append(roots,
			sessiondata.SkillRoot{
				Dir:        filepath.Join(home, "skills"),
				Source:     sessiondata.SkillRootRunner,
				Precedence: 0,
			},
			sessiondata.SkillRoot{
				Dir:        filepath.Join(home, ".agents", "skills"),
				Source:     sessiondata.SkillRootAgents,
				Precedence: 1,
			},
		)
	}
	return sessionadapter.SkillSupport{Roots: roots, Prefixes: []string{"/"}}
}
