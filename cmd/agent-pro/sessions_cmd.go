package main

import (
	"os"

	"github.com/xhd2015/agent-pro/agent/sessionscli"
)

// handleSessions is the wiring: the command lives in agent/sessionscli so it can
// be tested without a process.
func handleSessions(args []string) error {
	return sessionscli.Run(args, os.Stdout, os.Stderr, os.UserHomeDir)
}
