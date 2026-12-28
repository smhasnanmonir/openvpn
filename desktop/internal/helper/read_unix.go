//go:build unix

package helper

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

// openBoundedRegular opens path with O_NOFOLLOW, checks the opened file's
// owner and mode with fstat, and reads from that same descriptor. This closes
// the lstat-then-read race and prevents reading another user's root-only
// files (for example /etc/shadow) through --credentials.
func openBoundedRegular(path string, max int64, allowedUID int) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if err == syscall.ELOOP {
			return nil, fmt.Errorf("%s is a symlink; refusing to follow a link as root", path)
		}
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("cannot determine the owner of %s", path)
	}
	// When an unprivileged caller invoked the helper (sudo/pkexec/setuid),
	// only files owned by that exact user are acceptable. A root-owned file
	// such as /etc/shadow must never be readable on the caller's behalf.
	if int(sys.Uid) != allowedUID {
		if allowedUID == 0 {
			return nil, fmt.Errorf("%s is owned by uid %d, not root; refusing to read it as root", path, sys.Uid)
		}
		return nil, fmt.Errorf("%s is owned by uid %d, not by the invoking user (uid %d); refusing to read it as root", path, sys.Uid, allowedUID)
	}
	if allowedUID != 0 && st.Mode().Perm()&0o400 == 0 {
		return nil, fmt.Errorf("%s is not readable by the invoking user (mode %o)", path, st.Mode().Perm())
	}
	if st.Size() > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	if unsafeMode(st) {
		return nil, fmt.Errorf("%s is writable by other users (mode %o); refusing to run it as root", path, st.Mode().Perm())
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
