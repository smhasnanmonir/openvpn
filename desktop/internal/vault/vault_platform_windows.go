//go:build windows

package vault

import (
	"errors"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func protectPrivateDir(path string) error { return protectPrivatePath(path, true) }
func protectPrivateFile(path string) error {
	return protectPrivatePath(path, false)
}

// protectPrivatePath applies an explicit user+SYSTEM DACL (D69). Directories
// use inheritable (OI/CI) ACEs so existing and new children keep access for
// the user; a protected non-inheritable DACL would leave children with an
// empty DACL and lock the user out (P1).
func protectPrivatePath(path string, isDir bool) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("read the current user: %w", err)
	}
	sddl := "D:P(A;;FA;;;S-1-5-18)(A;;FA;;;" + user.User.Sid.String() + ")"
	if isDir {
		sddl = "D:P(A;OICI;FA;;;S-1-5-18)(A;OICI;FA;;;" + user.User.Sid.String() + ")"
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	err = windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil,
	)
	if errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
		// FAT/exFAT have no ACLs.
		return nil
	}
	return err
}

// ProtectDataDir applies the private DACL to an application data directory
// created by EnsureDataDir. It refuses "." so a relative vault path can never
// rewrite the ACL of the current directory.
func ProtectDataDir(dir string) error {
	if dir == "" || filepath.Clean(dir) == "." {
		return nil
	}
	return protectPrivateDir(dir)
}

func aclUnsupported(err error) bool {
	return errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.ERROR_INVALID_FUNCTION)
}

func retryableRename(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
