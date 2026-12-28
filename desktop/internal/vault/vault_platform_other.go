//go:build !windows

package vault

import "os"

func protectPrivateDir(path string) error  { return os.Chmod(path, 0o700) }
func protectPrivateFile(path string) error { return os.Chmod(path, 0o600) }

func retryableRename(error) bool { return false }
