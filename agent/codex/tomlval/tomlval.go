// Package tomlval renders TOML values for Codex -c/--config overrides.
//
// Codex splits an override key on every '.', without honouring TOML quoted
// keys, and then uses each segment verbatim (quotes included). A map-valued
// setting whose keys are user data (absolute project paths, provider ids) must
// therefore travel as one inline-table value: only the value is parsed as TOML,
// so arbitrary keys stay intact. See openai/codex#66554.
package tomlval

import (
	"fmt"
	"strings"
)

// Entry is one key/value pair of an inline table. Key is rendered as a TOML
// basic string; Value must already be a TOML value (string, number, boolean,
// inline table, or array).
type Entry struct {
	Key   string
	Value string
}

// String renders s as a TOML basic string.
func String(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Table renders a single-line inline table in the given order.
func Table(entries []Entry) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, e := range entries {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(String(e.Key))
		b.WriteByte('=')
		b.WriteString(e.Value)
	}
	b.WriteByte('}')
	return b.String()
}
