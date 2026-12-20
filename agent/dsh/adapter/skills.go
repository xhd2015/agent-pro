package adapter

import (
	"path/filepath"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SkillSupport is where this DSH home loads skills from.
//
// The home's own agents/skills: that is the directory DSH reads, and it is the
// one a skills install targets. Any other home -- a second DSH directory, a dsh
// pinned to another user's tree -- answers from its own path, which is why this
// hangs off the source and not off a per-runner-kind table.
//
// Nothing outside the home is listed. ~/.agents/skills is a different home's
// directory, and claiming it here would answer for a reader's tree this source
// does not own.
func (a *Adapter) SkillSupport() sessionadapter.SkillSupport {
	home := filepath.Clean(a.src.Home)
	roots := make([]sessiondata.SkillRoot, 0, 1)
	if home != "" && home != "." {
		roots = append(roots,
			sessiondata.SkillRoot{
				Dir:        filepath.Join(home, "agents", "skills"),
				Source:     sessiondata.SkillRootRunner,
				Precedence: 0,
			},
		)
	}
	return sessionadapter.SkillSupport{Roots: roots, Prefixes: []string{"/"}}
}
