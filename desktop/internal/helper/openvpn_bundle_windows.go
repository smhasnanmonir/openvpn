//go:build windows

package helper

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

// msiexec reports "success, reboot required" with 3010. The TAP driver can
// still be in use by another adapter, so treat it as installed.
const msiexecRebootRequired = 3010

// openLockedReadOnly opens path read-only with FILE_SHARE_READ only (no write
// or delete sharing) and without following reparse points, so the hash is
// computed from the same file that msiexec reads and nobody can replace it
// while the installer runs.
func openLockedReadOnly(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("%s is a reparse point; refusing to install it", path)
	}
	return os.NewFile(uintptr(h), path), nil
}

// ensureOpenVPNAvailable installs the bundled OpenVPN engine when the machine
// has none, so `install-service` leaves a working client behind. It returns a
// message for the caller to print when it installed something.
//
// It runs after the helper service exists: the GUI waits for the helper token,
// and the installer takes long enough that running it first would exhaust that
// wait.
func ensureOpenVPNAvailable() (string, error) {
	if _, err := findOpenVPN(); err == nil {
		return "", nil
	}
	expected, ok := bundledOpenVPNSHA256(runtime.GOARCH)
	if !ok {
		return "", fmt.Errorf("openvpn.exe was not found and this build bundles no installer for %s", runtime.GOARCH)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	src := bundledMSIPath(filepath.Dir(exe))
	if st, err := os.Stat(src); err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("openvpn.exe was not found; install OpenVPN %s or place %s next to the app", bundledOpenVPNVersion, bundledOpenVPNMSI)
	}

	// Stage into a SYSTEM/Administrators-only directory under ProgramData,
	// created atomically with an explicit security descriptor, then hash the
	// copy through a handle opened with no write sharing. Installing straight
	// from the app directory would let anything running as the user replace
	// the installer after it is checked.
	if err := ensureSecureStateDir(StateDir); err != nil {
		return "", err
	}
	dir, err := secureTempDir()
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	staged := filepath.Join(dir, bundledOpenVPNMSI)
	if err := copyRegularFile(src, staged, 0o600); err != nil {
		return "", err
	}
	locked, err := openLockedReadOnly(staged)
	if err != nil {
		return "", err
	}
	defer locked.Close()
	h := sha256.New()
	if _, err := io.Copy(h, locked); err != nil {
		return "", err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, expected) {
		return "", fmt.Errorf("refusing to install %s: sha256 %s, want %s", src, got, expected)
	}
	if _, err := locked.Seek(0, io.SeekStart); err != nil {
		return "", err
	}

	// Keep the MSI log in the protected ProgramData state directory so it
	// survives the run for troubleshooting (D61).
	logPath := filepath.Join(StateDir, "openvpn-install.log")
	_ = writeFile(logPath, nil, 0o600)

	sysDir, err := windows.GetSystemDirectory()
	if err != nil {
		return "", fmt.Errorf("locate the Windows system directory: %w", err)
	}
	msiexecPath := filepath.Join(sysDir, "msiexec.exe")

	// The elevated helper runs in a console window the user can see while this
	// takes a minute, so say what is happening instead of sitting silent.
	fmt.Printf("installing OpenVPN %s (bundled)\n", bundledOpenVPNVersion)
	out, err := exec.Command(msiexecPath, "/i", staged, "/qn", "/norestart", "/L*v", logPath).CombinedOutput()
	if err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != msiexecRebootRequired {
			return "", fmt.Errorf("install OpenVPN %s: %w: %s (log: %s)", bundledOpenVPNVersion, err, strings.TrimSpace(string(out)), logPath)
		}
	}
	if _, err := findOpenVPN(); err != nil {
		return "", fmt.Errorf("OpenVPN %s was installed but %w", bundledOpenVPNVersion, err)
	}
	return "installed OpenVPN " + bundledOpenVPNVersion + " (log: " + logPath + ")", nil
}
