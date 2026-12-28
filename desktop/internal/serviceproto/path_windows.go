//go:build windows

package serviceproto

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// rejectReparseComponents rejects a reparse point (junction, symlink, mount
// point, ...) on every path component. This prevents a user-controlled
// directory from redirecting a privileged write into Program Files.
func rejectReparseComponents(path string) error {
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	rest := strings.TrimPrefix(clean, volume)
	rest = strings.TrimLeft(rest, `\/`)
	cur := volume + string(filepath.Separator)
	if volume == "" {
		return errors.New("path is not absolute")
	}
	for _, part := range strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' }) {
		cur = filepath.Join(cur, part)
		p, err := windows.UTF16PtrFromString(cur)
		if err != nil {
			return err
		}
		attrs, err := windows.GetFileAttributes(p)
		if err != nil {
			if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
				return nil
			}
			return err
		}
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return fmt.Errorf("%s is a reparse point; refusing to follow it", cur)
		}
	}
	return nil
}

func stripExtendedPath(p string) string {
	clean := filepath.Clean(p)
	if strings.HasPrefix(clean, `\\?\UNC\`) {
		return `\\` + clean[len(`\\?\UNC\`):]
	}
	if strings.HasPrefix(clean, `\\?\`) {
		return clean[4:]
	}
	return clean
}

func longPathName(path string) string {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return path
	}
	buf := make([]uint16, 32768)
	n, err := windows.GetLongPathName(p, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) >= len(buf) {
		return path
	}
	return windows.UTF16ToString(buf[:n])
}

// VerifyFinalPath checks that an already-opened handle refers to the expected
// path after Windows resolves junctions, symlinks and short names. This closes
// the check-then-open TOCTOU on intermediate reparse points.
func VerifyFinalPath(h windows.Handle, expected string) error {
	buf := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return err
	}
	if n == 0 || int(n) >= len(buf) {
		return fmt.Errorf("cannot resolve the final path of %s", expected)
	}
	final := stripExtendedPath(windows.UTF16ToString(buf[:n]))
	want := stripExtendedPath(longPathName(filepath.Clean(expected)))
	if !strings.EqualFold(final, want) {
		return fmt.Errorf("%s resolves to %s; refusing to follow a redirected path", want, final)
	}
	return nil
}

// verifyDirPath opens dir without following a reparse point and verifies its
// opened handle resolves to the expected path.
func verifyDirPath(dir string) error {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a reparse point; refusing to follow it", dir)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is not a directory", dir)
	}
	return VerifyFinalPath(h, dir)
}

func mkdirSecure(dir string) error {
	clean := filepath.Clean(dir)
	if !filepath.IsAbs(clean) {
		return errors.New("service config directory must be absolute")
	}
	volume := filepath.VolumeName(clean)
	rest := strings.TrimLeft(strings.TrimPrefix(clean, volume), `\/`)
	cur := volume + string(filepath.Separator)
	for _, part := range strings.FieldsFunc(rest, func(r rune) bool { return r == '\\' || r == '/' }) {
		cur = filepath.Join(cur, part)
		p, err := windows.UTF16PtrFromString(cur)
		if err != nil {
			return err
		}
		attrs, err := windows.GetFileAttributes(p)
		if err == nil {
			if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
				return fmt.Errorf("%s is a reparse point; refusing to follow it", cur)
			}
			if attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
				return fmt.Errorf("%s is not a directory", cur)
			}
		} else if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			if err := os.Mkdir(cur, 0o700); err != nil {
				return err
			}
		} else {
			return err
		}
		if err := verifyDirPath(cur); err != nil {
			return err
		}
	}
	return nil
}

func createTempSecure(dir, pattern string) (*os.File, string, error) {
	for i := 0; i < 16; i++ {
		var b [12]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, "", err
		}
		name := filepath.Join(dir, pattern+hex.EncodeToString(b[:]))
		p, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return nil, "", err
		}
		h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
			windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			if errors.Is(err, windows.ERROR_FILE_EXISTS) {
				continue
			}
			return nil, "", err
		}
		if err := VerifyFinalPath(h, name); err != nil {
			_ = windows.CloseHandle(h)
			_ = os.Remove(name)
			return nil, "", err
		}
		return os.NewFile(uintptr(h), name), name, nil
	}
	return nil, "", errors.New("could not create a unique service config file")
}

func checkTargetPath(path string) error {
	clean := filepath.Clean(path)
	if err := rejectReparseComponents(clean); err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(clean)
	if err != nil {
		return err
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil
		}
		return err
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a reparse point; refusing to replace it", clean)
	}
	if attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("%s is a directory", clean)
	}
	return nil
}

func renameSecure(oldpath, newpath string) error {
	dir := filepath.Dir(newpath)
	if err := rejectReparseComponents(dir); err != nil {
		return err
	}
	if err := verifyDirPath(dir); err != nil {
		return err
	}
	return os.Rename(oldpath, newpath)
}
