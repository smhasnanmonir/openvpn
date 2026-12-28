//go:build !unix && !windows

package serviceproto

import (
	"fmt"
	"io"
	"os"
)

func mkdirSecure(dir string) error { return os.MkdirAll(dir, 0o700) }

func checkTargetPath(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("%s is a directory", path)
	}
	return nil
}

func renameSecure(oldpath, newpath string) error { return os.Rename(oldpath, newpath) }

func readConfigFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory", path)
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

func createTempSecure(dir, pattern string) (*os.File, string, error) {
	f, err := os.CreateTemp(dir, pattern+"*")
	if err != nil {
		return nil, "", err
	}
	return f, f.Name(), nil
}
