//go:build unix

package helper

import (
	"os"
	"syscall"
)

// killParentProcess sends SIGTERM to the OpenVPN process that ran the hook.
// OpenVPN 2.7's route-up script runner ignores the script's exit code, so the
// hook itself must stop the parent when the DNS policy refuses the connection.
func killParentProcess() error {
	return syscall.Kill(os.Getppid(), syscall.SIGTERM)
}
