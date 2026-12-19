package sessiondata

// SkillRoot is one directory a runner loads skills from, and who owns the tree.
//
// The layout is the runner's own knowledge, which is why it is a DTO here and
// not a table in the host: DSH nests skills under agents/, every other runner
// keeps them at <home>/skills, and a third runner will answer differently
// again. A host that hardcoded either path would be right for one runner and
// silently wrong for the next.
type SkillRoot struct {
	// Dir is the directory scanned for <name>/SKILL.md.
	Dir string
	// Source says which tree this is, so a caller can report which copy won.
	Source SkillRootSource
	// Precedence orders roots; a lower number is read first and wins when two
	// roots hold the same skill.
	Precedence int
}

// SkillRootSource is which tree a root belongs to.
type SkillRootSource string

const (
	// SkillRootRunner is the runner's own directory under its home.
	SkillRootRunner SkillRootSource = "runner"
	// SkillRootAgents is the reader's shared ~/.agents/skills, which some
	// runners load and some do not.
	SkillRootAgents SkillRootSource = "agents"
	// SkillRootProject is a skills directory inside the session's workspace.
	SkillRootProject SkillRootSource = "project"
	// SkillRootExtra is a directory the reader configured.
	SkillRootExtra SkillRootSource = "extra"
)
