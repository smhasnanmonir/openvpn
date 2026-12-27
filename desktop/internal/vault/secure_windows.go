//go:build windows

package vault

import (
	"os"

	"golang.org/x/sys/windows"
)

func currentUserSID() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}

func applyDACL(path, sddl string) error {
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

// secureDataDir sets an inheritable DACL granting only the signed-in user and
// SYSTEM, so newly created files inside the directory stay readable by the
// same account after a restart.
func secureDataDir(dir string) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	sddl := "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + sid + ")"
	return applyDACL(dir, sddl)
}

// repairFileAccess restores a readable/writable DACL on files written by older
// versions. The owner always has implicit WRITE_DAC, so this works even when
// the current DACL is empty.
func repairFileAccess(path string) error {
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	sddl := "D:P(A;;FA;;;SY)(A;;FA;;;" + sid + ")"
	return applyDACL(path, sddl)
}
