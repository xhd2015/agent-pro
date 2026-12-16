// Package defaults assembles the built-in runner adapters.
//
// A consumer (eluc) asks for factories here instead of importing each runner's
// adapter package, so adding a runner is one registration in this package and
// no consumer change.
package defaults

import (
	codexadapter "github.com/xhd2015/agent-pro/agent/codex/adapter"
	dshadapter "github.com/xhd2015/agent-pro/agent/dsh/adapter"
	grokadapter "github.com/xhd2015/agent-pro/agent/grok/adapter"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// Factories returns the built-in runner adapter factories.
func Factories() []sessionadapter.Factory {
	return []sessionadapter.Factory{
		dshadapter.NewFactory(),
		codexadapter.NewFactory(),
		grokadapter.NewFactory(),
	}
}
