//go:build windows

package serviceinstall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

// allowTestCleanup restores a DACL that includes the current user so t.TempDir
// can always remove the protected test directories.
func allowTestCleanup(t *testing.T, paths ...string) {
	t.Helper()
	sid, err := resolveUserSID("")
	if err != nil {
		t.Logf("cleanup: resolve user SID: %v", err)
		return
	}
	sddl := "D:P(A;;FA;;;S-1-5-18)(A;;FA;;;S-1-5-32-544)(A;;FA;;;" + sid + ")"
	t.Cleanup(func() {
		for _, p := range paths {
			sd, err := windows.SecurityDescriptorFromString(sddl)
			if err != nil {
				continue
			}
			dacl, _, err := sd.DACL()
			if err != nil {
				continue
			}
			_ = windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT,
				windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
		}
	})
}

func TestWindowsTokenACLs(t *testing.T) {
	if !privileged() {
		t.Skip("requires an elevated administrator token to apply SYSTEM/Administrators ACLs")
	}
	dir := t.TempDir()
	helper := filepath.Join(dir, "helper.exe")
	if err := os.WriteFile(helper, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	system := filepath.Join(dir, "system", "service.json")
	user := filepath.Join(dir, "user", "service.json")
	allowTestCleanup(t, filepath.Dir(system), system, filepath.Dir(user), user)
	t.Setenv("OPENVPN_DESKTOP_SYSTEM_CONFIG", system)
	opts, err := normalize(Options{HelperPath: helper, UserConfig: user})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ensureConfig(opts); err != nil {
		t.Fatal(err)
	}
	if err := protectConfigFiles(system, user, ""); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{system, user} {
		if _, err := serviceproto.Load(p); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
}

func TestRemoveOrSchedule(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gone")
	if err := removeOrSchedule(path, false); err != nil {
		t.Fatalf("missing path should be ignored: %v", err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeOrSchedule(path, false); err != nil {
		t.Fatalf("removeOrSchedule: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still exists: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !sameRunningExecutable(exe) {
		t.Fatalf("%s should match the running executable", exe)
	}
	if !sameRunningExecutable(strings.ToUpper(filepath.Clean(exe))) {
		t.Fatal("running executable comparison must be case-insensitive")
	}
	if sameRunningExecutable(filepath.Join(dir, "other.exe")) {
		t.Fatal("a different path matched the running executable")
	}
}

func TestInstalledHelperPathInProgramFiles(t *testing.T) {
	p, err := installedHelperPath()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p) != "openvpn-desktop-helper.exe" {
		t.Fatalf("path = %q", p)
	}
}

func TestPathWithinProfile(t *testing.T) {
	if !pathWithinProfile(`C:\Users\alice\AppData\Roaming\openvpn-desktop\service.json`, `C:\Users\alice`) {
		t.Fatal("path under the profile was rejected")
	}
	if pathWithinProfile(`C:\Users\alice2\AppData\service.json`, `C:\Users\alice`) {
		t.Fatal("sibling path was accepted")
	}
	if pathWithinProfile(`C:\Users\alice`, `C:\Users\alice`) {
		t.Fatal("profile directory itself was accepted as a file path")
	}
}

func TestExpandShortNamesWithMissingTail(t *testing.T) {
	long := filepath.Join(t.TempDir(), "averylongdirectoryname")
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatal(err)
	}
	long = expandShortNames(long)
	p, err := windows.UTF16PtrFromString(long)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(p, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		t.Skipf("GetShortPathName: %v", err)
	}
	short := windows.UTF16ToString(buf[:n])
	if strings.EqualFold(short, long) {
		t.Skip("8.3 short names are disabled on this volume")
	}
	got := expandShortNames(filepath.Join(short, "missing", "service.json"))
	want := filepath.Join(long, "missing", "service.json")
	if !strings.EqualFold(got, want) {
		t.Fatalf("expandShortNames = %q, want %q", got, want)
	}
	if !pathWithinProfile(got, long) {
		t.Fatalf("%q should be within %q", got, long)
	}
}
