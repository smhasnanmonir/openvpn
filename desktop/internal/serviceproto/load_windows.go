//go:build windows

package serviceproto

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/windows"
)

func readConfigFile(path string) ([]byte, error) {
	if err := rejectReparseComponents(path); err != nil {
		return nil, err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return nil, fmt.Errorf("%s is a reparse point; refusing to read it", path)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return nil, fmt.Errorf("%s is a directory", path)
	}
	if err := VerifyFinalPath(h, path); err != nil {
		return nil, err
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return nil, fmt.Errorf("read the owner of %s: %w", path, err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return nil, fmt.Errorf("read the owner of %s: %w", path, err)
	}
	if !configOwnerAllowed(owner) {
		return nil, fmt.Errorf("%s is owned by %s, which is not allowed to own a service configuration", path, owner.String())
	}
	size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	if size > 64<<10 {
		return nil, fmt.Errorf("service config is too large")
	}
	data, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 64<<10 {
		return nil, fmt.Errorf("service config is too large")
	}
	return data, nil
}

func configOwnerAllowed(owner *windows.SID) bool {
	if owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return true
	}
	tok, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || tok.User.Sid == nil {
		return false
	}
	return owner.Equals(tok.User.Sid)
}
