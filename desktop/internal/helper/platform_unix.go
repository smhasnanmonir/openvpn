//go:build !windows

package helper

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// minimalEnv passes only a fixed environment to OpenVPN. The DNS policy now
// travels through a root-owned policy file, never through setenv/env.
func minimalEnv(opt runOptions) []string {
	return []string{
		"HOME=/root",
		"PATH=/usr/sbin:/usr/bin:/sbin:/bin",
		"LC_ALL=C",
	}
}

func isPrivileged() bool { return os.Geteuid() == 0 }

func unsafeMode(st os.FileInfo) bool { return st.Mode().Perm()&0o022 != 0 }

func supportsKillSwitch() bool { return runtime.GOOS == "linux" }

func dnsUpdownArgs() []string { return []string{"--dns-updown", "disable"} }

// openVPNScriptQuote quotes a path for OpenVPN's script-command parser, which
// splits with quote and backslash handling like parse_line.
func openVPNScriptQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"'\\") {
		return s
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

func platformRunArgs(self, policyPath string) []string {
	// --script-security 2 is still required for the helper's own root-owned
	// hooks. The profile sanitizer/allowlist must reject every user script;
	// this code only ever passes the absolute helper path it built itself.
	up := openVPNScriptQuote(self) + " dns-up --policy " + openVPNScriptQuote(policyPath)
	down := openVPNScriptQuote(self) + " dns-down --policy " + openVPNScriptQuote(policyPath)
	return []string{
		"--script-security", "2",
		"--route-up", up,
		"--down", down,
		"--down-pre",
	}
}

func secureDir(dir string) error { return os.Chmod(dir, 0o700) }

// ensureSecureStateDir creates the persistent root-only state directory and
// refuses a symlink or a directory owned by anyone but root.
func ensureSecureStateDir(dir string) error {
	if st, err := os.Lstat(dir); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return errors.New("state directory " + dir + " is a symlink")
		}
		if !st.IsDir() {
			return errors.New("state directory " + dir + " is not a directory")
		}
	} else if !os.IsNotExist(err) {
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
		return errors.New("state directory " + dir + " is not a real directory")
	}
	if !stateDirOwnedByRoot(st) {
		return errors.New("state directory " + dir + " is not owned by root")
	}
	return secureDir(dir)
}

func secureTempDir() (string, error) {
	dir, err := os.MkdirTemp(StateDir, "svc-")
	if err != nil {
		return "", err
	}
	if err := secureDir(dir); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func configureServiceChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func afterServiceChildStart(*exec.Cmd) error { return nil }

// terminateServiceChild stops the service's `run` child (and its OpenVPN
// child). Closing stopIO triggers the stdin-EOF graceful path; a process
// group SIGTERM is sent as well. The force kill runs only if the child has
// not exited (done still open), so a reused pid is never signalled.
func terminateServiceChild(cmd *exec.Cmd, stopIO func() error, done <-chan struct{}) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	default:
	}
	if stopIO != nil {
		_ = stopIO()
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	go func() {
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-timer.C:
		}
		select {
		case <-done:
			return
		default:
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
	}()
	return nil
}

// runStop implements the stdin-EOF stop for `helper run`: SIGTERM, wait up
// to ten seconds, and kill only if the process is still running.
type runStop struct{}

func prepareRunStop() (*runStop, []string, error) { return &runStop{}, nil, nil }

func (r *runStop) Close() {}

func (r *runStop) Stop(cmd *exec.Cmd, mgmtAddr, mgmtPass string, done <-chan struct{}) {
	_ = mgmtAddr
	_ = mgmtPass
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
		return
	case <-timer.C:
	}
	select {
	case <-done:
		return
	default:
	}
	_ = cmd.Process.Kill()
}
