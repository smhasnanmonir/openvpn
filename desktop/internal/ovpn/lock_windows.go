//go:build windows

package ovpn

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

type handleSessionLock struct{ h windows.Handle }

func (l *handleSessionLock) Close() error {
	if l == nil || l.h == 0 || l.h == windows.InvalidHandle {
		return nil
	}
	err := windows.CloseHandle(l.h)
	l.h = windows.InvalidHandle
	return err
}

func openLockHandle(path string, create bool) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	disposition := uint32(windows.OPEN_EXISTING)
	if create {
		disposition = windows.OPEN_ALWAYS
	}
	return windows.CreateFile(
		p,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0, // share mode 0: another process cannot open or delete it
		nil,
		disposition,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
}

// lockSessionDir keeps <dir>/.lock open with share mode 0 for the session's
// lifetime (P6).
func lockSessionDir(dir string) (io.Closer, error) {
	h, err := openLockHandle(filepath.Join(dir, ".lock"), true)
	if err != nil {
		return nil, err
	}
	return &handleSessionLock{h: h}, nil
}

// sessionDirLocked reports whether a live session holds the directory lock.
func sessionDirLocked(dir string) bool {
	path := filepath.Join(dir, ".lock")
	if _, err := os.Stat(path); err != nil {
		return false
	}
	h, err := openLockHandle(path, false)
	if err != nil {
		if errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return true
		}
		return false
	}
	_ = windows.CloseHandle(h)
	return false
}
