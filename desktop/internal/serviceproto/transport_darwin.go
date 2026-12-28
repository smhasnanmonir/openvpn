//go:build darwin

package serviceproto

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const defaultSocketPath = "/Library/Application Support/OpenVPN Desktop/helper.sock"

// Listen binds a Unix socket inside the root-owned 0755 helper directory. The
// socket is mode 0666 so the unprivileged GUI user can connect; the token
// challenge-response, peer-credential check and the root-owned directory
// prevent impersonation.
func Listen(cfg Config) (net.Listener, error) {
	path := defaultSocketPath
	if cfg.Endpoint != "" {
		path = cfg.Endpoint
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		if st, err := os.Lstat(dir); err != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			return nil, fmt.Errorf("%s is not a real directory", dir)
		}
	} else {
		if err := ensureSocketDir(filepath.Dir(path)); err != nil {
			return nil, err
		}
	}
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if cfg.Endpoint == "" {
			if sys, ok := st.Sys().(*syscall.Stat_t); !ok || sys.Uid != 0 {
				return nil, fmt.Errorf("%s is not owned by root", path)
			}
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	mode := os.FileMode(0o666)
	if cfg.Endpoint != "" {
		mode = 0o600
	}
	if err := os.Chmod(path, mode); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func ensureSocketDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("%s is not a real directory", dir)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || sys.Uid != 0 {
		return fmt.Errorf("%s is not owned by root", dir)
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by group or other users", dir)
	}
	if st.Mode().Perm() != 0o755 {
		if err := os.Chmod(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func dialTransport(ctx context.Context, cfg Config) (net.Conn, error) {
	path := defaultSocketPath
	if cfg.Endpoint != "" {
		path = cfg.Endpoint
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	return d.DialContext(ctx, "unix", path)
}

func ProcessUserSID() (string, error) { return "", nil }
