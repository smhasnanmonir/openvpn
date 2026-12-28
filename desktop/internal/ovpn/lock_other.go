//go:build !unix && !windows

package ovpn

import (
	"io"
	"os"
	"path/filepath"
)

type fileSessionLock struct{ f *os.File }

func (l *fileSessionLock) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

func lockSessionDir(dir string) (io.Closer, error) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	return &fileSessionLock{f: f}, nil
}

func sessionDirLocked(string) bool { return false }
