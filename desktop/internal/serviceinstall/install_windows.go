//go:build windows

package serviceinstall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

func privileged() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

func resolveUserSID(raw string) (string, error) {
	if strings.TrimSpace(raw) != "" {
		sid, err := windows.StringToSid(raw)
		if err != nil {
			return "", fmt.Errorf("invalid --user-sid %q: %w", raw, err)
		}
		return sid.String(), nil
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("read the installing user: %w", err)
	}
	if user.User.Sid == nil {
		return "", errors.New("the process token has no user SID")
	}
	return user.User.Sid.String(), nil
}

func rejectReparseComponents(path string) error {
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	if volume == "" {
		return fmt.Errorf("%s is not an absolute path", path)
	}
	rest := strings.TrimLeft(strings.TrimPrefix(clean, volume), `\/`)
	cur := volume + string(filepath.Separator)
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

// openNoReparse opens path with FILE_FLAG_OPEN_REPARSE_POINT, rejects a
// reparse point on every component and on the final object, and returns a
// handle for SetSecurityInfo.
func openNoReparse(path string, isDir bool, access uint32) (windows.Handle, error) {
	if err := rejectReparseComponents(filepath.Dir(path)); err != nil {
		return 0, err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	flags := uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if isDir {
		flags |= windows.FILE_FLAG_BACKUP_SEMANTICS
	}
	h, err := windows.CreateFile(p, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return 0, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		windows.CloseHandle(h)
		return 0, fmt.Errorf("%s is a reparse point", path)
	}
	if err := serviceproto.VerifyFinalPath(h, path); err != nil {
		windows.CloseHandle(h)
		return 0, err
	}
	isDirectory := info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if isDir != isDirectory {
		windows.CloseHandle(h)
		if isDir {
			return 0, fmt.Errorf("%s is not a directory", path)
		}
		return 0, fmt.Errorf("%s is a directory", path)
	}
	return h, nil
}

func setHandleProtectedDACL(h windows.Handle, sddl string) error {
	return setHandleProtectedSecurity(h, sddl, nil)
}

// setHandleProtectedSecurity applies a protected DACL and, when owner is
// non-nil, sets the object owner as well. Everything happens on an already
// opened no-reparse handle.
func setHandleProtectedSecurity(h windows.Handle, sddl string, owner *windows.SID) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if owner != nil {
		info |= windows.OWNER_SECURITY_INFORMATION
	}
	return windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, info, owner, nil, dacl, nil)
}

// systemOwnerSID returns SYSTEM when the helper runs as SYSTEM, otherwise
// Administrators, matching the explicit owner used for ProgramData.
func systemOwnerSID() (*windows.SID, error) {
	if windowsOwnerSID() == "SY" {
		return windows.StringToSid("S-1-5-18")
	}
	return windows.StringToSid("S-1-5-32-544")
}

func windowsOwnerSID() string {
	if tok, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil && tok.User.Sid != nil {
		if tok.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
			return "SY"
		}
	}
	return "BA"
}

// ensureProgramDataDir creates (or validates) the system config directory
// with an explicit Administrators/SYSTEM owner and protected DACL. A
// pre-existing directory owned by anyone else is refused.
func ensureProgramDataDir(dir string) error {
	sddl := "O:" + windowsOwnerSID() + "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(p, sa); err != nil {
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) && !errors.Is(err, windows.ERROR_FILE_EXISTS) {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	h, err := openNoReparse(dir, true, windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer windows.CloseHandle(h)
	sec, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the owner of %s: %w", dir, err)
	}
	owner, _, err := sec.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("read the owner of %s: %w", dir, err)
	}
	if !owner.IsWellKnown(windows.WinLocalSystemSid) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return fmt.Errorf("%s is owned by %s, not SYSTEM or Administrators; remove it and reinstall", dir, owner.String())
	}
	if err := setHandleProtectedDACL(h, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"); err != nil {
		return fmt.Errorf("protect %s: %w", dir, err)
	}
	return nil
}

// protectConfigFiles applies explicit DACLs to the system and per-user token
// files and their directories, opening each path without following junctions
// or symlinks and applying the ACL on the opened handle.
func protectConfigFiles(systemPath, userConfig, userSID string) error {
	if userSID == "" {
		resolved, err := resolveUserSID("")
		if err != nil {
			return err
		}
		userSID = resolved
	}
	sysOwner, err := systemOwnerSID()
	if err != nil {
		return err
	}
	type item struct {
		path  string
		isDir bool
		sddl  string
		owner *windows.SID
	}
	items := []item{
		{filepath.Dir(systemPath), true, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", sysOwner},
		{systemPath, false, "D:P(A;;FA;;;SY)(A;;FA;;;BA)", sysOwner},
		{filepath.Dir(userConfig), true, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + userSID + ")", nil},
		{userConfig, false, "D:P(A;;FA;;;SY)(A;;FA;;;" + userSID + ")", nil},
	}
	for _, it := range items {
		h, err := openNoReparse(it.path, it.isDir, windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER|windows.FILE_READ_ATTRIBUTES)
		if err != nil {
			return fmt.Errorf("protect %s: %w", it.path, err)
		}
		err = setHandleProtectedSecurity(h, it.sddl, it.owner)
		windows.CloseHandle(h)
		if err != nil {
			return fmt.Errorf("protect %s: %w", it.path, err)
		}
	}
	return nil
}

// validateUserConfigProfile requires the per-user token file to lie under the
// profile directory registered for the installing SID. With over-the-shoulder
// UAC the elevated process otherwise sees the administrator's identity; the
// unelevated GUI must pass its own SID and cannot use it to write a token file
// into another account's profile or an arbitrary location.
func validateUserConfigProfile(userConfig, userSID string) error {
	profileDir, err := userProfileDir(userSID)
	if err != nil {
		return err
	}
	// Compare long-form paths: %TEMP% and other user paths are often 8.3
	// short names (C:\Users\RUNNER~1) while ProfileImagePath is long.
	if !pathWithinProfile(expandShortNames(userConfig), expandShortNames(profileDir)) {
		return fmt.Errorf("--user-config %s is not under the profile directory %s of user %s; pass the current user's --user-sid", userConfig, profileDir, userSID)
	}
	return nil
}

func userProfileDir(userSID string) (string, error) {
	if strings.TrimSpace(userSID) == "" {
		return "", errors.New("user SID is required to validate --user-config")
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\`+userSID,
		registry.QUERY_VALUE)
	if err != nil {
		return "", fmt.Errorf("look up the profile directory for %s: %w", userSID, err)
	}
	defer k.Close()
	dir, _, err := k.GetStringValue("ProfileImagePath")
	if err != nil || strings.TrimSpace(dir) == "" {
		return "", fmt.Errorf("read ProfileImagePath for %s: %w", userSID, err)
	}
	// ProfileImagePath is REG_EXPAND_SZ (for example %SystemDrive%\Users\...).
	expanded, err := registry.ExpandString(dir)
	if err != nil {
		return "", fmt.Errorf("expand ProfileImagePath for %s: %w", userSID, err)
	}
	return filepath.Clean(expanded), nil
}

// expandShortNames converts 8.3 short components to their long names. The
// file (and possibly its parent) may not exist yet, so it expands the deepest
// existing ancestor and re-appends the missing tail unchanged. It only
// normalizes the spelling for comparison; reparse points are still rejected
// later when the files are opened.
func expandShortNames(path string) string {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return clean
	}
	var tail []string
	cur := clean
	for {
		if long, ok := getLongPathName(cur); ok {
			return filepath.Join(append([]string{long}, tail...)...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

func getLongPathName(path string) (string, bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", false
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetLongPathName(p, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) >= len(buf) {
		return "", false
	}
	return windows.UTF16ToString(buf[:n]), true
}

func pathWithinProfile(path, profileDir string) bool {
	p := filepath.Clean(path)
	base := filepath.Clean(profileDir)
	if p == "" || base == "" || !filepath.IsAbs(p) || !filepath.IsAbs(base) {
		return false
	}
	prefix := base + string(filepath.Separator)
	return len(p) > len(prefix) && strings.EqualFold(p[:len(prefix)], prefix)
}

// InstalledVersion returns the version written by the last install, or "".
func InstalledVersion() string {
	target, err := installedHelperPath()
	if err != nil {
		return ""
	}
	return readVersion(filepath.Join(filepath.Dir(target), "helper.version"))
}

func installedHelperPath() (string, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil || base == "" {
		return "", fmt.Errorf("locate Program Files: %w", err)
	}
	return filepath.Join(base, "OpenVPN Desktop", "openvpn-desktop-helper.exe"), nil
}

// Install copies the helper into Program Files, verifies the copy's signature
// against the running executable, writes the system and per-user tokens, and
// creates or replaces the automatic LocalSystem service. An existing service
// is stopped before the executable is replaced, so an upgrade does not hit a
// locked binary.
func Install(opts Options) error {
	if !privileged() {
		return fmt.Errorf("install-service must run as administrator")
	}
	userSID, err := resolveUserSID(opts.UserSID)
	if err != nil {
		return err
	}
	opts.UserSID = userSID
	opts, err = normalize(opts)
	if err != nil {
		return err
	}
	if err := validateUserConfigProfile(opts.UserConfig, opts.UserSID); err != nil {
		return err
	}
	target, err := installedHelperPath()
	if err != nil {
		return err
	}
	systemPath, err := serviceproto.SystemPath()
	if err != nil {
		return err
	}
	if err := ensureProgramDataDir(filepath.Dir(systemPath)); err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to the service manager: %w", err)
	}
	defer m.Disconnect()
	stopAndDelete(m)

	if !sameFile(opts.HelperPath, target) {
		if err := copyFile(opts.HelperPath, target, 0o755); err != nil {
			return fmt.Errorf("install helper to %s: %w", target, err)
		}
	}
	running, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate the running helper: %w", err)
	}
	if err := verifySignedCopy(target, running); err != nil {
		return err
	}
	if _, err := ensureConfig(opts); err != nil {
		return err
	}
	if err := protectConfigFiles(systemPath, opts.UserConfig, opts.UserSID); err != nil {
		return err
	}
	if err := writeVersion(filepath.Dir(target), opts.Version); err != nil {
		return err
	}

	s, err := m.CreateService(WindowsServiceName, target, mgr.Config{
		DisplayName:  "OpenVPN Desktop Helper",
		Description:  "Privileged OpenVPN helper for OpenVPN Desktop",
		StartType:    mgr.StartAutomatic,
		ErrorControl: mgr.ErrorNormal,
	}, "service", "--config", systemPath)
	if err != nil {
		return fmt.Errorf("create service: %w", err)
	}
	defer s.Close()
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 15 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 60 * time.Second},
	}, 86400); err != nil {
		return fmt.Errorf("set service recovery actions: %w", err)
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("set service recovery on non-crash failures: %w", err)
	}
	if err := s.Start(); err != nil {
		return fmt.Errorf("start service: %w", err)
	}
	return nil
}

func stopAndDelete(m *mgr.Mgr) {
	s, err := m.OpenService(WindowsServiceName)
	if err != nil {
		return
	}
	_, _ = s.Control(svc.Stop)
	for i := 0; i < 40; i++ {
		st, qerr := s.Query()
		if qerr != nil || st.State == svc.Stopped {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	_ = s.Delete()
	s.Close()
	for i := 0; i < 40; i++ {
		s, err := m.OpenService(WindowsServiceName)
		if err != nil {
			return
		}
		s.Close()
		time.Sleep(250 * time.Millisecond)
	}
}

// Uninstall stops and deletes the service. It keeps configuration unless
// Purge is set.
func Uninstall(opts Options) error {
	if !privileged() {
		return fmt.Errorf("uninstall-service must run as administrator")
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(WindowsServiceName)
	if err == nil {
		_, _ = s.Control(svc.Stop)
		for i := 0; i < 40; i++ {
			st, qerr := s.Query()
			if qerr != nil || st.State == svc.Stopped {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if err := s.Delete(); err != nil {
			s.Close()
			return err
		}
		s.Close()
	}
	if opts.Purge {
		if systemPath, err := serviceproto.SystemPath(); err == nil {
			_ = os.Remove(systemPath)
		}
		userPath := opts.UserConfig
		if userPath == "" {
			userPath, _ = serviceproto.UserPath()
		}
		_ = os.Remove(userPath)
		if target, err := installedHelperPath(); err == nil {
			// When the installed helper runs uninstall-service it is deleting
			// its own running image, which Windows refuses with
			// ACCESS_DENIED. Schedule that image (and any locked file or the
			// directory that contains it) for deletion at reboot instead.
			if err := removeOrSchedule(target, sameRunningExecutable(target)); err != nil {
				return err
			}
			version := filepath.Join(filepath.Dir(target), "helper.version")
			if err := removeOrSchedule(version, true); err != nil {
				return err
			}
			if err := removeOrSchedule(filepath.Dir(target), true); err != nil {
				return err
			}
		}
	}
	return nil
}

func sameRunningExecutable(path string) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(path), filepath.Clean(exe))
}

// removeOrSchedule removes path; when removal fails and scheduling is allowed
// (the running image, or a file/directory locked by it), it schedules the
// deletion for the next reboot and reports that in the command output.
func removeOrSchedule(path string, allowSchedule bool) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !allowSchedule {
		return err
	}
	p, convErr := windows.UTF16PtrFromString(path)
	if convErr != nil {
		return err
	}
	if moveErr := windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT); moveErr != nil {
		return fmt.Errorf("remove %s: %w (could not schedule deletion at reboot: %v)", path, err, moveErr)
	}
	fmt.Printf("scheduled %s for deletion on reboot\n", path)
	return nil
}
