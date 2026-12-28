//go:build !unix && !windows

package helper

import "os"

// Unsupported platforms have no OS file lock; helper Main refuses to run there.
func tryLockFileExclusive(*os.File) (bool, error) { return true, nil }

func unlockFile(*os.File) error { return nil }
