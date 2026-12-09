//go:build !windows

package crush

import "syscall"

// terminateProcess asks a child server to stop, with the portable shape of a
// polite shutdown: SIGTERM first, so it can flush its state.
func terminateProcess(pid int) {
	_ = syscall.Kill(pid, syscall.SIGTERM)
}
