//go:build linux

package helper

import (
	"errors"
	"os"
	"syscall"
)

// becomeRealRoot switches the setuid helper to real uid/gid 0 after all
// untrusted input files have been read, so the root re-executed DNS hooks see
// ruid 0 and are not mistaken for an unprivileged setuid invocation.
func becomeRealRoot() error {
	if err := syscall.Setresgid(0, 0, 0); err != nil {
		return err
	}
	if err := syscall.Setresuid(0, 0, 0); err != nil {
		return err
	}
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		return errors.New("real uid is still not root after setresuid")
	}
	return nil
}
