//go:build windows

package helper

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/windows"

	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

// openBoundedRegular opens path without following reparse points, checks the
// opened file's attributes, size and owner, and reads from that same handle.
func openBoundedRegular(path string, max int64, allowedUID int) ([]byte, error) {
	_ = allowedUID // Windows has no real/effective uid split for the helper.
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, err
	}
	var fileInfo windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fileInfo); err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	if fileInfo.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("%s is a reparse point; refusing to follow it as SYSTEM", path)
	}
	if fileInfo.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("%s is a directory, not a regular file", path)
	}
	if err := serviceproto.VerifyFinalPath(h, path); err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	size := int64(fileInfo.FileSizeHigh)<<32 | int64(fileInfo.FileSizeLow)
	if size > max {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	ok, err := fileOwnerAllowed(h)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("read the owner of %s: %w", path, err)
	}
	if !ok {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("%s is owned by an untrusted account; refusing to read it as SYSTEM", path)
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	return data, nil
}

// fileOwnerAllowed reports whether the owner of handle is the current process
// user, SYSTEM, or the Administrators group.
func fileOwnerAllowed(h windows.Handle) (bool, error) {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false, err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return false, err
	}
	if owner == nil {
		return false, nil
	}
	if owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return true, nil
	}
	tokUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false, err
	}
	return owner.Equals(tokUser.User.Sid), nil
}
