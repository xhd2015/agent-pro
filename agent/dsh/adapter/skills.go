package adapter

import (
	"path/filepath"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SkillSupport is where this DSH home loads skills from.
//
// The home's own agents/skills comes first: that is the directory DSH reads, and
// it is the one a skills install targets. ~/.agents/skills is the open
// agent-skills standard, which DSH also loads, so a skill the reader put there
// is found without a read path. Any other home -- a second DSH directory, a dsh
// pinned to another user's tree -- answers from its own paths, which is why this
// hangs off the source and not off a per-runner-kind table.
func (a *Adapter) SkillSupport() sessionadapter.SkillSupport {
	home := filepath.Clean(a.src.Home)
	roots := make([]sessiondata.SkillRoot, 0, 2)
	if home != "" && home != "." {
		roots = append(roots,
			sessiondata.SkillRoot{
				Dir:        filepath.Join(home, "agents", "skills"),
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
