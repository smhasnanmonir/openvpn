//go:build windows

package ovpn

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

func installSupported(bundled string) bool {
	st, err := os.Stat(bundled)
	return err == nil && st.Mode().IsRegular()
}

var procShellExecuteExW = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskNoAsync        = 0x00000100
	swShowNormal          = 1
	waitObject0           = 0x00000000
)

// shellExecuteInfo mirrors SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	cbSize         uint32
	fMask          uint32
	hwnd           uintptr
	lpVerb         *uint16
	lpFile         *uint16
	lpParameters   *uint16
	lpDirectory    *uint16
	nShow          int32
	hInstApp       uintptr
	lpIDList       unsafe.Pointer
	lpClass        *uint16
	hkeyClass      uintptr
	dwHotKey       uint32
	hIconOrMonitor uintptr
	hProcess       uintptr
}

const helperInstallTimeout = 5 * time.Minute

// InstallHelper starts the bundled helper with a UAC prompt, waits for the
// elevated process to exit and verifies its exit code, then waits for the
// per-user token file. The helper copies itself into Program Files, writes the
// tokens and creates the LocalSystem service.
func InstallHelper(h HelperInfo) error {
	src := h.BundledPath
	if src == "" {
		src = h.Path
	}
	if src == "" {
		return fmt.Errorf("the bundled helper was not found")
	}
	userConfig, err := serviceproto.UserPath()
	if err != nil {
		return err
	}
	userSID := ""
	if token, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil {
		userSID = token.User.Sid.String()
	}
	args := "install-service --helper " + winQuote(src) + " --user-config " + winQuote(userConfig)
	if userSID != "" {
		args += " --user-sid " + userSID
	}
	if err := shellExecuteRunAsWait(src, args, helperInstallTimeout); err != nil {
		return err
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := serviceproto.Load(userConfig); err == nil {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return fmt.Errorf("the helper exited without writing the per-user token; check the service install log and try again")
}

// shellExecuteRunAsWait elevates file with verb "runas", waits for the process
// to exit (bounded by timeout) and returns an error for a non-zero exit code or
// a cancelled UAC prompt. ShellExecute alone does not wait for the installer.
func shellExecuteRunAsWait(file, params string, timeout time.Duration) error {
	// ShellExecuteExW is a COM-era shell API; initialize an STA on this
	// goroutine's thread and pair it with CoUninitialize.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if coErr := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); coErr == nil || coErr == syscall.Errno(1) {
		defer windows.CoUninitialize()
	}

	verb, err := windows.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	filePtr, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	argPtr, err := windows.UTF16PtrFromString(params)
	if err != nil {
		return err
	}
	info := shellExecuteInfo{
		fMask:        seeMaskNoCloseProcess | seeMaskNoAsync,
		lpVerb:       verb,
		lpFile:       filePtr,
		lpParameters: argPtr,
		nShow:        swShowNormal,
	}
	info.cbSize = uint32(unsafe.Sizeof(info))
	r, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		if errors.Is(callErr, windows.ERROR_CANCELLED) {
			return fmt.Errorf("administrator approval was cancelled")
		}
		return fmt.Errorf("administrator approval failed: %w", callErr)
	}
	if info.hProcess == 0 {
		return fmt.Errorf("the elevated helper process did not start")
	}
	handle := windows.Handle(info.hProcess)
	defer windows.CloseHandle(handle)

	event, err := windows.WaitForSingleObject(handle, uint32(timeout/time.Millisecond))
	if err != nil {
		return fmt.Errorf("wait for the helper installer: %w", err)
	}
	if event != waitObject0 {
		return fmt.Errorf("the helper installer did not finish within %s", timeout)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		return fmt.Errorf("read the helper installer exit code: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("the helper installer failed with exit code %d", code)
	}
	return nil
}

func winQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t") {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}
