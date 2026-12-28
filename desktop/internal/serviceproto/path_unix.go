//go:build unix

package serviceproto

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// rejectUntrustedSymlinks walks every existing component of path and rejects
// symlinks that are not owned by root. Root-owned system links such as macOS
// /var -> /private/var are allowed.
func rejectUntrustedSymlinks(path string) error {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	cur := "/"
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			sys, ok := st.Sys().(*syscall.Stat_t)
			if !ok || sys.Uid != 0 {
				return fmt.Errorf("%s is a symlink not owned by root; refusing to follow it", cur)
			}
		}
	}
	return nil
}

func mkdirSecure(dir string) error {
	if err := rejectUntrustedSymlinks(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("%s is not a real directory", dir)
	}
	return nil
}

func checkTargetPath(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; refusing to replace it", path)
	}
	if st.IsDir() {
		return fmt.Errorf("%s is a directory", path)
	}
	return nil
}

func renameSecure(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }

func createTempSecure(dir, pattern string) (*os.File, string, error) {
	f, err := os.CreateTemp(dir, pattern+"*")
	if err != nil {
		return nil, "", err
	}
	return f, f.Name(), nil
}
