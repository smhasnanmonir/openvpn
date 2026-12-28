//go:build windows

package serviceproto

import (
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
			continue
		}
		if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return err
		}
		if err := os.Mkdir(cur, 0o700); err != nil {
			return err
		}
	}
	return nil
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
	if err := rejectReparseComponents(filepath.Dir(newpath)); err != nil {
		return err
	}
	return os.Rename(oldpath, newpath)
}
