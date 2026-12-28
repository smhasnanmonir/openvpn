//go:build !linux && !darwin

package helper

import "errors"

func becomeRealRoot() error {
	return errors.New("switching to a real root uid is only implemented on Linux and macOS")
}
