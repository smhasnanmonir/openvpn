//go:build !windows

package vault

import (
	"os"
	"path/filepath"
)

func protectPrivateDir(path string) error  { return os.Chmod(path, 0o700) }
func protectPrivateFile(path string) error { return os.Chmod(path, 0o600) }

// ProtectDataDir applies private permissions to an application data directory
// created by EnsureDataDir. It refuses ".".
func ProtectDataDir(dir string) error {
	if dir == "" || filepath.Clean(dir) == "." {
		return nil
	}
	return protectPrivateDir(dir)
}

func aclUnsupported(error) bool { return false }

func retryableRename(error) bool { return false }
