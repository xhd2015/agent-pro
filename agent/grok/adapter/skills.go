package adapter

import (
	"path/filepath"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SkillSupport is where Grok loads skills from.
//
// Source.Home is the Grok home itself, so skills live at <home>/skills. A root
// outside the home would be a guess about which directory a reader meant, and a
// wrong guess here is the failure this capability exists to prevent.
//
// Only "/" opens a gesture: "$name" is Codex's spelling, and offering it here
// would be the host promising a form this runner does not parse.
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
	return sessionadapter.SkillSupport{Roots: roots, Prefixes: []string{"/"}}
}
