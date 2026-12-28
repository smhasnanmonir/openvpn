//go:build windows

package vault

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

func protectPrivateDir(path string) error  { return protectPrivatePath(path) }
func protectPrivateFile(path string) error { return protectPrivatePath(path) }

// protectPrivatePath applies an explicit user+SYSTEM DACL (D69). Custom data
// directories from OPENVPN_DESKTOP_DATA_DIR would otherwise keep whatever
// inherited ACL the parent directory has.
func protectPrivatePath(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("read the current user: %w", err)
	}
	sddl := "D:P(A;;FA;;;S-1-5-18)(A;;FA;;;" + user.User.Sid.String() + ")"
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil,
	)
}

func retryableRename(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
