//go:build unix

package ovpn

import (
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

type fileSessionLock struct{ f *os.File }

func (l *fileSessionLock) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	_ = unix.Flock(int(l.f.Fd()), unix.LOCK_UN)
	err := l.f.Close()
	l.f = nil
	return err
}

// lockSessionDir creates <dir>/.lock and holds an exclusive flock for the
// session's lifetime (P6).
func lockSessionDir(dir string) (io.Closer, error) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &fileSessionLock{f: f}, nil
}

// sessionDirLocked reports whether a live session holds the directory lock.
func sessionDirLocked(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR, 0o600)
	if err != nil {
		return !os.IsNotExist(err)
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return true
	}
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
	return false
}
