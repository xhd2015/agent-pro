package sessionadapter

import (
	"sort"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SkillSupporter is the optional capability of a runner whose skill layout or
// gesture prefixes differ from the conservative default.
//
// It answers a question about the runner, not about one session: which
// directories this runner loads skills from, and which characters open a
// gesture in a prompt it receives. Both used to live in the host as a switch on
// the runner name, which meant every new runner needed an edit in the host and
// any runner the host had not heard of was silently treated as "reads nothing".
type SkillSupporter interface {
	SkillSupport() SkillSupport
}

// SkillSupport is one runner's answer: the directories it scans, lowest
// precedence first, and the prefixes it accepts for a gesture.
type SkillSupport struct {
	// Roots are the directories this runner loads skills from. A root that does
	// not exist is not an error: a runner that never had a skill simply matches
	// none.
	Roots []sessiondata.SkillRoot
	// Prefixes are the characters that open a gesture in a prompt this runner
	// receives. Codex answers {"$", "/"}; DSH and Grok answer {"/"}.
	Prefixes []string
}

// SkillSupportOf answers one adapter's layout, falling back to the conservative
// default when it does not implement SkillSupporter.
//
// The default is deliberately minimal -- no roots and "/" only -- because the
// two mistakes are not equal. A host that believes the runner cannot find a
// skill writes the read path, and the prompt is merely verbose. A host that
// believes the runner can find one, wrongly, sends a gesture that loads nothing
// and the agent answers as if the skill did not exist. That second failure is
// what "no such skill in catalog named eluc-session" looked like from the reader
// side; so an undeclared runner answers "cannot find it" until it says
// otherwise.
func SkillSupportOf(adapter Adapter) SkillSupport {
	if supporter, ok := adapter.(SkillSupporter); ok {
		return NormalizeSkillSupport(supporter.SkillSupport())
	}
	return NormalizeSkillSupport(SkillSupport{})
}

// NormalizeSkillSupport fills in the default prefix and sorts roots by
// precedence, so a caller never has to repeat either rule.
func NormalizeSkillSupport(support SkillSupport) SkillSupport {
	prefixes := make([]string, 0, len(support.Prefixes))
	seen := make(map[string]bool, len(support.Prefixes))
	for _, prefix := range support.Prefixes {
		prefix = strings.TrimSpace(prefix)
		if prefix == "" || seen[prefix] {
			continue
		}
		seen[prefix] = true
		prefixes = append(prefixes, prefix)
	}
	if len(prefixes) == 0 {
		prefixes = []string{"/"}
	}
	roots := make([]sessiondata.SkillRoot, 0, len(support.Roots))
	for _, root := range support.Roots {
		if strings.TrimSpace(root.Dir) == "" {
			continue
		}
		roots = append(roots, root)
	}
	sort.SliceStable(roots, func(i, j int) bool {
		return roots[i].Precedence < roots[j].Precedence
	})
	return SkillSupport{Roots: roots, Prefixes: prefixes}
}

// SkillSupport answers one configured source's layout.
//
// It goes through the registry rather than the factory because the answer
// depends on the source's own home: two DSH homes have different skill
// directories, so a per-runner-kind table would answer one of them wrongly.
func (r *Registry) SkillSupport(sourceID string) (SkillSupport, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return NormalizeSkillSupport(SkillSupport{}), err
	}
	return SkillSupportOf(adapter), nil
}
