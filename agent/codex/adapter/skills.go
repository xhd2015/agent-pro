package adapter

import (
	"path/filepath"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SkillSupport is where Codex loads skills from, and the prefixes its prompts
// accept.
//
// Codex reads its own ~/.codex/skills first and the open agent-skills standard
// beside it, which is the layout agent/codex/skills already states. Both are
// listed here so a skill the reader installed in either place needs no read
// path. The project-local .agents/skills is not a root: this adapter is asked
// about one source's home, not about a session's workspace, and a root that
// named the wrong checkout would claim a skill is findable when it is not.
//
// Codex takes both "$name" and "/name" for a gesture, so both are answered.
// This is the fact the host used to hardcode as "is this codex?".
func (a *Adapter) SkillSupport() sessionadapter.SkillSupport {
	home := filepath.Clean(a.src.Home)
	roots := make([]sessiondata.SkillRoot, 0, 2)
	if home != "" && home != "." {
		roots = append(roots,
			sessiondata.SkillRoot{
				Dir:        filepath.Join(home, ".codex", "skills"),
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
	return sessionadapter.SkillSupport{Roots: roots, Prefixes: []string{"$", "/"}}
}
