//go:build !unix

package ovpn

import "os"

// openForOverwrite opens path and verifies it is the same regular file seen by
// Lstat (P6).
func openForOverwrite(path string, st os.FileInfo) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, st) {
		_ = f.Close()
		return nil, os.ErrInvalid
	}
	return f, nil
}
