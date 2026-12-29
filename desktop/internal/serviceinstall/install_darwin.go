//go:build darwin

package serviceinstall

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

const (
	macHelperPath = "/Library/PrivilegedHelperTools/" + Label
	macPlistPath  = "/Library/LaunchDaemons/" + Label + ".plist"
	macSystemDir  = "/Library/Application Support/OpenVPN Desktop"
	macOpenVPN    = "/Library/Application Support/OpenVPN Desktop/bin/openvpn"
)

func privileged() bool { return os.Geteuid() == 0 }

// InstalledVersion returns the version written by the last install, or "".
func InstalledVersion() string {
	return readVersion(filepath.Join(macSystemDir, "helper.version"))
}

// findOpenVPNSource locates the distribution OpenVPN binary. An explicit
// --openvpn path is only reachable from a real root invocation; the
// OPENVPN_DESKTOP_OPENVPN environment variable is ignored.
func findOpenVPNSource(explicit string) (string, error) {
	if explicit != "" {
		if st, err := os.Stat(explicit); err == nil && st.Mode().IsRegular() {
			return explicit, nil
		}
		return "", fmt.Errorf("OpenVPN binary %s is not a regular file", explicit)
	}
	candidates := []string{
		"/usr/local/sbin/openvpn",
		"/opt/homebrew/sbin/openvpn",
		"/usr/local/bin/openvpn",
		"/opt/homebrew/bin/openvpn",
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p, nil
		}
	}
	return "", fmt.Errorf("OpenVPN 2.7+ was not found; install it from Homebrew or the official package first")
}

func configOwner(userConfig, userName string) (int, int, error) {
	name := userName
	if name == "" {
		if u, err := user.Current(); err == nil && u.Uid != "0" {
			name = u.Username
		}
	}
	if name == "" {
		parts := strings.Split(filepath.Clean(userConfig), string(filepath.Separator))
		for i, p := range parts {
			if p == "Users" && i+1 < len(parts) {
				name = parts[i+1]
				break
			}
		}
	}
	if name == "" {
		return 0, 0, fmt.Errorf("cannot determine the GUI user for %s; pass --user", userConfig)
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, fmt.Errorf("look up user %q: %w", name, err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return 0, 0, err
	}
	return uid, gid, nil
}

// rootOwnedNoWrite reports whether path is an absolute path whose every
// component is owned by root and not group/other writable.
func rootOwnedNoWrite(path string, wantDir bool) bool {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return false
	}
	st, err := os.Stat(clean)
	if err != nil {
		return false
	}
	if wantDir != st.IsDir() {
		return false
	}
	if st.Mode().Perm()&0o022 != 0 {
		return false
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !ok || sys.Uid != 0 {
		return false
	}
	dir := filepath.Dir(clean)
	for {
		dst, err := os.Stat(dir)
		if err != nil || !dst.IsDir() || dst.Mode().Perm()&0o022 != 0 {
			return false
		}
		if sys, ok := dst.Sys().(*syscall.Stat_t); !ok || sys.Uid != 0 {
			return false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return true
		}
		dir = parent
	}
}

func chmodChownNoFollow(path string, mode os.FileMode, uid, gid int) error {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if err == syscall.ELOOP {
			return fmt.Errorf("%s is a symlink; refusing to chmod/chown it", path)
		}
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	if err := f.Chmod(mode); err != nil {
		return err
	}
	return f.Chown(uid, gid)
}

func ensureRootDir(dir string, mode os.FileMode) error {
	if err := os.MkdirAll(dir, mode); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("%s is not a real directory", dir)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !ok || sys.Uid != 0 {
		return fmt.Errorf("%s is not owned by root", dir)
	}
	return chmodChownNoFollowDir(dir, mode)
}

func chmodChownNoFollowDir(dir string, mode os.FileMode) error {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		if err == syscall.ELOOP {
			return fmt.Errorf("%s is a symlink; refusing to chmod it", dir)
		}
		return err
	}
	f := os.NewFile(uintptr(fd), dir)
	defer f.Close()
	return f.Chmod(mode)
}

// writeUserConfigAsUser creates the per-user directory and token file after
// dropping the effective uid/gid to the GUI user. Symlinks under the user's
// home therefore resolve with the user's privileges and can never redirect a
// root write or chown.
func writeUserConfigAsUser(userConfig string, uid, gid int, cfg serviceproto.Config) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	origGroups, _ := os.Getgroups()
	if err := syscall.Setgroups([]int{gid}); err != nil {
		return err
	}
	if err := syscall.Setegid(gid); err != nil {
		_ = syscall.Setgroups(origGroups)
		return err
	}
	dropped := false
	restore := func() {
		if dropped {
			_ = syscall.Seteuid(0)
		}
		_ = syscall.Setegid(0)
		_ = syscall.Setgroups(origGroups)
	}
	if err := syscall.Seteuid(uid); err != nil {
		restore()
		return err
	}
	dropped = true
	dir := filepath.Dir(userConfig)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		restore()
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		restore()
		return fmt.Errorf("the user config directory %s is not a real directory", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		restore()
		return err
	}
	if err := serviceproto.Save(userConfig, cfg); err != nil {
		restore()
		return fmt.Errorf("write %s: %w", userConfig, err)
	}
	if err := os.Chmod(userConfig, 0o600); err != nil {
		restore()
		return err
	}
	restore()
	return nil
}

func otoolDependencies(path string) ([]string, error) {
	out, err := exec.Command("/usr/bin/otool", "-L", path).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("otool -L %s: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	return parseOtoolDependencies(string(out)), nil
}

func installNameTool(args ...string) error {
	out, err := exec.Command("/usr/bin/install_name_tool", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("install_name_tool %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func adhocSign(path string) error {
	out, err := exec.Command("/usr/bin/codesign", "--force", "--sign", "-", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("codesign %s: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// bundleMachODeps copies every non-root-owned dylib dependency of path into
// the root-owned libDir and rewrites the load commands. Dependencies that
// remain under a non-root-owned path are refused.
func bundleMachODeps(path, libDir string, copied map[string]string) error {
	deps, err := otoolDependencies(path)
	if err != nil {
		return err
	}
	for _, dep := range deps {
		if dep == path {
			continue
		}
		// Apple system libraries (often only in the macOS 11+ dyld shared
		// cache, so not stat-able) and root-owned builds are already trusted.
		if trustedSystemDep(dep) || rootOwnedNoWrite(dep, false) {
			continue
		}
		if strings.HasPrefix(dep, "@") || !filepath.IsAbs(dep) {
			return fmt.Errorf("refusing to install: %s depends on %s, which cannot be resolved to a root-owned path", path, dep)
		}
		if !rootOwnedNoWrite(dep, false) {
			target, ok := copied[dep]
			if !ok {
				// Homebrew reaches one dylib through several spellings
				// (opt/openssl@3/lib/... and Cellar/openssl@3/<ver>/lib/...).
				// Deduplicate by the resolved file so those share one copy;
				// genuinely different files with the same name still collide.
				real, err := filepath.EvalSymlinks(dep)
				if err != nil {
					return fmt.Errorf("resolve dylib %s: %w", dep, err)
				}
				if prevTarget, seen := copied["real:"+real]; seen {
					copied[dep] = prevTarget
					if err := installNameTool("-change", dep, prevTarget, path); err != nil {
						return err
					}
					continue
				}
				base := filepath.Base(dep)
				if base == "" || base == "." || base == string(filepath.Separator) {
					return fmt.Errorf("refusing to install: invalid dependency %s", dep)
				}
				target = filepath.Join(libDir, base)
				if prev, exists := copied["target:"+target]; exists && prev != real {
					return fmt.Errorf("dylib name collision for %s (%s and %s)", target, prev, real)
				}
				copied[dep] = target
				copied["real:"+real] = target
				copied["target:"+target] = real
				if err := copyFile(dep, target, 0o755); err != nil {
					return fmt.Errorf("copy dylib %s: %w", dep, err)
				}
				if err := chmodChownNoFollow(target, 0o755, 0, 0); err != nil {
					return err
				}
				if err := installNameTool("-id", target, target); err != nil {
					return err
				}
				if err := bundleMachODeps(target, libDir, copied); err != nil {
					return err
				}
				if err := adhocSign(target); err != nil {
					return err
				}
				if err := chmodChownNoFollow(target, 0o555, 0, 0); err != nil {
					return err
				}
			}
			if err := installNameTool("-change", dep, target, path); err != nil {
				return err
			}
		}
	}
	return nil
}

func verifyBundledDeps(path string, seen map[string]bool) error {
	if seen[path] {
		return nil
	}
	seen[path] = true
	deps, err := otoolDependencies(path)
	if err != nil {
		return err
	}
	for _, dep := range deps {
		if dep == path {
			continue
		}
		if trustedSystemDep(dep) {
			continue
		}
		if !rootOwnedNoWrite(dep, false) {
			return fmt.Errorf("refusing to install: %s still loads %s from a non-root-owned path", path, dep)
		}
		if strings.HasPrefix(dep, macSystemDir+"/") {
			if err := verifyBundledDeps(dep, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyOpenVPNWithDeps installs a root-owned OpenVPN with every non-system
// dylib copied into root-owned storage and load paths rewritten. This stops a
// Homebrew OpenVPN from loading libcrypto from user-owned /opt/homebrew.
func copyOpenVPNWithDeps(source, target string) error {
	binDir := filepath.Dir(target)
	libDir := filepath.Join(macSystemDir, "lib")
	if err := ensureRootDir(binDir, 0o755); err != nil {
		return err
	}
	if err := ensureRootDir(libDir, 0o755); err != nil {
		return err
	}
	if !sameFile(source, target) {
		if err := copyFile(source, target, 0o755); err != nil {
			return fmt.Errorf("copy OpenVPN to %s: %w", target, err)
		}
	}
	if err := chmodChownNoFollow(target, 0o755, 0, 0); err != nil {
		return err
	}
	copied := map[string]string{}
	if err := bundleMachODeps(target, libDir, copied); err != nil {
		return err
	}
	if err := adhocSign(target); err != nil {
		return err
	}
	if err := chmodChownNoFollow(target, 0o755, 0, 0); err != nil {
		return err
	}
	return verifyBundledDeps(target, map[string]bool{})
}

// codesignDetails runs `codesign -dv --verbose=4` and parses the output.
func codesignDetails(path string) (codesignInfo, bool) {
	out, err := exec.Command("/usr/bin/codesign", "-dv", "--verbose=4", path).CombinedOutput()
	if err != nil {
		return codesignInfo{}, false
	}
	return parseCodesignDV(string(out)), true
}

func sha256File(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// verifyHelperSignature verifies the copied helper right after copying.
//
// If the running helper has a real Developer ID signature, the copy must be
// signed by the same Team ID and pass `codesign --verify --strict -R=...`.
// Unsigned and ad-hoc builds (Go ad-hoc signs darwin/arm64) have no Team ID
// to pin, so the copy must instead be byte-identical (SHA-256) to the running
// executable. A hash mismatch means the source was swapped during install.
func verifyHelperSignature(copyPath, sourcePath string) error {
	runner, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate the running helper: %w", err)
	}
	runnerInfo, runnerSigned := codesignDetails(runner)
	if runnerSigned && runnerInfo.isRealDeveloperID() {
		copyInfo, copySigned := codesignDetails(copyPath)
		if !copySigned || copyInfo.Adhoc {
			return errors.New("the running helper is Developer ID signed but the copied helper is not; refusing to install it")
		}
		if copyInfo.TeamID != runnerInfo.TeamID {
			return fmt.Errorf("the copied helper is signed by Team ID %q, not %q", copyInfo.TeamID, runnerInfo.TeamID)
		}
		req := fmt.Sprintf("anchor apple generic and certificate leaf[subject.OU] = %q", runnerInfo.TeamID)
		out, err := exec.Command("/usr/bin/codesign", "--verify", "--strict", "-R="+req, copyPath).CombinedOutput()
		if err != nil {
			return fmt.Errorf("the copied helper's code signature is invalid: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	runnerHash, err := sha256File(runner)
	if err != nil {
		return fmt.Errorf("hash the running helper: %w", err)
	}
	copyHash, err := sha256File(copyPath)
	if err != nil {
		return fmt.Errorf("hash the copied helper: %w", err)
	}
	if !bytes.Equal(runnerHash, copyHash) {
		return errors.New("the copied helper does not match the running helper byte-for-byte; the source changed during install")
	}
	_ = sourcePath
	return nil
}

// Install copies the helper and OpenVPN (with root-owned dylibs) into
// root-owned locations, writes the launchd daemon and tokens, and reloads the
// daemon.
func Install(opts Options) error {
	if !privileged() {
		return fmt.Errorf("install-service must run as root")
	}
	opts, err := normalize(opts)
	if err != nil {
		return err
	}
	source, err := findOpenVPNSource(opts.OpenVPNPath)
	if err != nil {
		return err
	}
	if err := ensureRootDir(filepath.Dir(macHelperPath), 0o755); err != nil {
		return err
	}
	if !sameFile(opts.HelperPath, macHelperPath) {
		if err := copyFile(opts.HelperPath, macHelperPath, 0o755); err != nil {
			return fmt.Errorf("install helper: %w", err)
		}
	}
	// Verify the copy, not the user-writable source, so a swap after the
	// copy cannot change what gets installed.
	if err := verifyHelperSignature(macHelperPath, opts.HelperPath); err != nil {
		return err
	}
	if err := chmodChownNoFollow(macHelperPath, 0o755, 0, 0); err != nil {
		return err
	}
	if err := copyOpenVPNWithDeps(source, macOpenVPN); err != nil {
		return fmt.Errorf("install OpenVPN: %w", err)
	}
	if err := ensureRootDir(macSystemDir, 0o755); err != nil {
		return err
	}
	if err := writeVersion(macSystemDir, opts.Version); err != nil {
		return err
	}

	uid, gid, err := configOwner(opts.UserConfig, opts.UserName)
	if err != nil {
		return err
	}
	opts.UserUID = uid
	cfg, err := ensureSystemConfig(opts)
	if err != nil {
		return err
	}
	systemPath, err := serviceproto.SystemPath()
	if err != nil {
		return err
	}
	if err := chmodChownNoFollow(systemPath, 0o600, 0, 0); err != nil {
		return err
	}
	if err := writeUserConfigAsUser(opts.UserConfig, uid, gid, cfg); err != nil {
		return err
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>serve</string>
    <string>--config</string>
    <string>%s</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ProcessType</key><string>Interactive</string>
</dict>
</plist>
`, Label, macHelperPath, systemPath)
	if err := os.WriteFile(macPlistPath, []byte(plist), 0o644); err != nil {
		return err
	}
	if err := os.Chown(macPlistPath, 0, 0); err != nil {
		return err
	}
	_ = exec.Command("/bin/launchctl", "bootout", "system/"+Label).Run()
	var out []byte
	var errBootstrap error
	for i := 0; i < 5; i++ {
		out, errBootstrap = exec.Command("/bin/launchctl", "bootstrap", "system", macPlistPath).CombinedOutput()
		if errBootstrap == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if errBootstrap != nil {
		return fmt.Errorf("launchctl bootstrap: %w: %s", errBootstrap, strings.TrimSpace(string(out)))
	}
	_ = exec.Command("/bin/launchctl", "enable", "system/"+Label).Run()
	return nil
}

// Uninstall removes the daemon. Purge also removes its configuration and
// root-owned OpenVPN copy.
func Uninstall(opts Options) error {
	if !privileged() {
		return fmt.Errorf("uninstall-service must run as root")
	}
	_ = exec.Command("/bin/launchctl", "bootout", "system/"+Label).Run()
	_ = os.Remove(macPlistPath)
	_ = os.Remove(macHelperPath)
	if opts.Purge {
		if systemPath, err := serviceproto.SystemPath(); err == nil {
			_ = os.Remove(systemPath)
		}
		userPath := opts.UserConfig
		if userPath == "" {
			userPath, _ = serviceproto.UserPath()
		}
		_ = os.Remove(userPath)
		_ = os.Remove(macOpenVPN)
		_ = os.Remove(filepath.Dir(macOpenVPN))
		_ = os.RemoveAll(filepath.Join(macSystemDir, "lib"))
		_ = os.Remove(filepath.Join(macSystemDir, "helper.version"))
	}
	return nil
}
