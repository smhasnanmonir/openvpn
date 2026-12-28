//go:build !unix && !windows

package helper

import (
	"fmt"
	"io"
	"os"
)

func openBoundedRegular(path string, max int64, allowedUID int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if st.Size() > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	if unsafeMode(st) {
		return nil, fmt.Errorf("%s is writable by other users (mode %o); refusing to read it as root", path, st.Mode().Perm())
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	return data, nil
}
