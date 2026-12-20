package adapter

import (
	"path/filepath"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SkillSupport is where Codex loads skills from, and the prefixes its prompts
// accept.
//
// Source.Home is the Codex home itself (~/.codex), which is what every other
// reader in this adapter joins against -- session_index.jsonl, the rollout
// directory. So the skill directory is <home>/skills, not <home>/.codex/skills:
// joining ".codex" onto a path that already ends in it answered
// ~/.codex/.codex/skills, a directory nothing reads, and a skill the reader had
// installed was reported invisible.
//
// The open agent-skills standard beside it is ~/.agents/skills, which is the
// *parent* home, not this one. It is deliberately not listed: this adapter is
// asked about one source's home, and a root outside it would be a guess about
// which reader's directory to trust. The project-local .agents/skills is absent
// for the same reason -- this answers a home, not a workspace.
//
// Codex takes both "$name" and "/name" for a gesture, so both are answered.
// This is the fact the host used to hardcode as "is this codex?".
func (a *Adapter) SkillSupport() sessionadapter.SkillSupport {
	home := filepath.Clean(a.src.Home)
	roots := make([]sessiondata.SkillRoot, 0, 1)
	if home != "" && home != "." {
		roots = append(roots,
			sessiondata.SkillRoot{
				Dir:        filepath.Join(home, "skills"),
				Source:     sessiondata.SkillRootRunner,
				Precedence: 0,
			},
		)
	}
	return sessionadapter.SkillSupport{Roots: roots, Prefixes: []string{"$", "/"}}
}
