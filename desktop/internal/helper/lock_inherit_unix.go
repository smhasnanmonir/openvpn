//go:build unix

package helper

import "os/exec"

// inheritSessionLock passes the lock descriptor to OpenVPN so the flock stays
// held even if the helper process is SIGKILLed while OpenVPN survives.
func inheritSessionLock(cmd *exec.Cmd, lock *sessionLock) {
	if cmd == nil || lock == nil || lock.file == nil {
		return
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, lock.file)
}
