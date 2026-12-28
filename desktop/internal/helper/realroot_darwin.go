//go:build darwin

package helper

import (
	"errors"
	"os"
	"syscall"
)

func becomeRealRoot() error {
	if err := syscall.Setregid(0, 0); err != nil {
		return err
	}
	if err := syscall.Setreuid(0, 0); err != nil {
		return err
	}
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		return errors.New("real uid is still not root after setreuid")
	}
	return nil
}
