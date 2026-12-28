//go:build !unix

package helper

import "os/exec"

// Windows child processes cannot inherit an ExtraFiles descriptor; the helper
// service keeps the session lock itself.
func inheritSessionLock(*exec.Cmd, *sessionLock) {}
