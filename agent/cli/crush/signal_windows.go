//go:build windows

package crush

import "os"

// terminateProcess stops a child server on Windows. There is no SIGTERM: the
// process is terminated, which is what the caller already escalates to when the
// polite path is unavailable.
func terminateProcess(pid int) {
	process, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	_ = process.Kill()
}
