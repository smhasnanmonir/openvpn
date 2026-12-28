//go:build windows

package helper

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

func minimalEnv(runOptions) []string { return nil } // inherit the service's System environment

func isPrivileged() bool {
	token := windows.GetCurrentProcessToken()
	return token.IsElevated()
}

// findOpenVPN ignores OPENVPN_DESKTOP_OPENVPN and PATH, and only looks in the
// real Program Files known folders.
func findOpenVPN() (string, error) {
	var dirs []string
	if dir, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0); err == nil && dir != "" {
		dirs = append(dirs, dir)
	}
	if dir, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFilesX86, 0); err == nil && dir != "" {
		if len(dirs) == 0 || !strings.EqualFold(dir, dirs[0]) {
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) == 0 {
		dirs = []string{`C:\Program Files`}
	}
	for _, dir := range dirs {
		p := filepath.Join(dir, "OpenVPN", "bin", "openvpn.exe")
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p, nil
		}
	}
	return "", fmt.Errorf("openvpn.exe was not found in Program Files; install OpenVPN 2.7+ with the bundled installer (TAP-Windows6)")
}

func unsafeMode(os.FileInfo) bool { return false }

func supportsKillSwitch() bool { return false }

func dnsUpdownArgs() []string { return nil }

// platformRunArgs selects TAP-Windows6 with --disable-dco. In OpenVPN 2.7
// --windows-driver is deprecated and ignored (options.c only logs a warning:
// the default driver is ovpn-dco, falling back to tap-windows6 for
// incompatible options), while --disable-dco forces
// WINDOWS_DRIVER_TAP_WINDOWS6. The bundled OpenVPN 2.7.1 MSI installs
// Drivers.TAPWindows6 by default (Feature Level 1 <= INSTALLLEVEL 2).
// --block-outside-dns installs WFP filters on the tunnel adapter and works
// with TAP-Windows6; --register-dns refreshes the resolver cache.
func platformRunArgs(string, string) []string {
	// OpenVPN 2.7 PUSH_UPDATE can carry "-block-outside-dns", which calls
	// remove_option and sets block_outside_dns=false; a pushed block-outside-dns
	// is also accepted. --pull-filter ignore matches after the PUSH_UPDATE
	// flag character is consumed, so it drops both forms; the host-supplied
	// block-outside-dns above remains active.
	return []string{
		"--disable-dco", "--block-outside-dns", "--register-dns",
		"--pull-filter", "ignore", "block-outside-dns",
	}
}

// windowsOwnerSID returns the owner SID used for root-owned helper state:
// SYSTEM when the process already runs as SYSTEM, Administrators otherwise.
func windowsOwnerSID() string {
	if tok, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil && tok.User.Sid != nil {
		if tok.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
			return "SY"
		}
	}
	return "BA"
}

// stateDirSDDL returns the owner and protected DACL for a helper directory.
func stateDirSDDL() string {
	return "O:" + windowsOwnerSID() + "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
}

func createWindowsDirSecure(path string) error {
	sd, err := windows.SecurityDescriptorFromString(stateDirSDDL())
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.CreateDirectory(p, sa)
}

// ensureSecureStateDir creates the state directory with an explicit
// Administrators-or-SYSTEM owner and a protected DACL. An existing directory
// with any other owner is refused (and reparse points are rejected).
func ensureSecureStateDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("the state directory is empty")
	}
	if !filepath.IsAbs(dir) {
		return errors.New("the state directory must be an absolute path")
	}
	if err := createWindowsDirSecure(dir); err != nil {
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) && !errors.Is(err, windows.ERROR_FILE_EXISTS) {
			return fmt.Errorf("create state directory %s: %w", dir, err)
		}
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		p,
		windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return fmt.Errorf("open state directory %s: %w", dir, err)
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("inspect state directory %s: %w", dir, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("state directory %s is a reparse point; refusing to use it", dir)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("state path %s is not a directory", dir)
	}
	if err := serviceproto.VerifyFinalPath(h, dir); err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the owner of %s: %w", dir, err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("read the owner of %s: %w", dir, err)
	}
	if !owner.IsWellKnown(windows.WinLocalSystemSid) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		return fmt.Errorf("state directory %s is owned by %s, not SYSTEM or Administrators; remove it and reinstall", dir, owner.String())
	}
	if err := setHandleProtectedDACL(h, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"); err != nil {
		return fmt.Errorf("protect state directory %s: %w", dir, err)
	}
	return nil
}

func setHandleProtectedDACL(h windows.Handle, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil)
}

// secureDir opens an existing directory without following a reparse point
// and applies the SYSTEM/Administrators protected DACL on its handle.
func secureDir(dir string) error {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		p,
		windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a reparse point", dir)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if err := serviceproto.VerifyFinalPath(h, dir); err != nil {
		return err
	}
	return setHandleProtectedDACL(h, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
}

// secureTempDir stages data in a SYSTEM/Administrators-only directory inside
// ProgramData rather than the user's TEMP, creating that directory atomically
// with an explicit security descriptor so there is no permissive race window.
func secureTempDir() (string, error) {
	if err := ensureSecureStateDir(StateDir); err != nil {
		return "", err
	}
	for i := 0; i < 16; i++ {
		var b [12]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		dir := filepath.Join(StateDir, "tmp-"+hex.EncodeToString(b[:]))
		err := createWindowsDirSecure(dir)
		if err == nil {
			return dir, nil
		}
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) {
			continue
		}
		return "", err
	}
	return "", errors.New("could not create a secure staging directory")
}

var (
	serviceJobOnce sync.Once
	serviceJob     windows.Handle
	serviceJobErr  error
)

func ensureServiceJob() (windows.Handle, error) {
	serviceJobOnce.Do(func() {
		h, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			serviceJobErr = err
			return
		}
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, err = windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
		if err != nil {
			windows.CloseHandle(h)
			serviceJobErr = err
			return
		}
		serviceJob = h
	})
	return serviceJob, serviceJobErr
}

// configureServiceChild starts the child suspended so it cannot spawn
// OpenVPN (or do any work) before afterServiceChildStart has assigned it to
// the Job Object.
func configureServiceChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
}

// afterServiceChildStart puts the helper child (and therefore OpenVPN's child)
// in a Job Object with KILL_ON_JOB_CLOSE so service stop/upgrade/crash cannot
// orphan processes that lock the helper binary, then resumes its suspended
// primary thread.
func afterServiceChildStart(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	job, err := ensureServiceJob()
	if err != nil {
		return fmt.Errorf("create the service job object: %w", err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(cmd.Process.Pid))
	if err != nil {
		return fmt.Errorf("open child process for the job object: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		return fmt.Errorf("assign child process to the job object: %w", err)
	}
	return resumeProcessThreads(uint32(cmd.Process.Pid))
}

func resumeProcessThreads(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("snapshot threads for pid %d: %w", pid, err)
	}
	defer windows.CloseHandle(snap)
	var entry windows.ThreadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Thread32First(snap, &entry); err != nil {
		return fmt.Errorf("enumerate threads for pid %d: %w", pid, err)
	}
	resumed := 0
	for {
		if entry.OwnerProcessID == pid {
			th, oerr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
			if oerr == nil {
				if _, rerr := windows.ResumeThread(th); rerr == nil {
					resumed++
				}
				_ = windows.CloseHandle(th)
			}
		}
		if err := windows.Thread32Next(snap, &entry); err != nil {
			break
		}
	}
	if resumed == 0 {
		return fmt.Errorf("no suspended threads found for pid %d", pid)
	}
	return nil
}

func system32Tool(name string) string {
	if dir, err := windows.GetSystemDirectory(); err == nil && dir != "" {
		return filepath.Join(dir, name)
	}
	return name
}

func forceKillTree(pid int) {
	if pid <= 0 {
		return
	}
	_ = exec.Command(system32Tool("taskkill.exe"), "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
}

// terminateServiceChild asks the run child to stop gracefully by closing its
// stdin pipe, waits, and only then force-kills the process tree.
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
		forceKillTree(pid)
		_ = cmd.Process.Kill()
	}()
	return nil
}

// runStop carries the Windows OpenVPN --service exit event. OpenVPN 2.7
// options.c parses `--service <event> [initial-state]`; win32.c opens a
// named manual-reset event and maps it to SIGTERM when it is signaled
// (initial state 1 makes OpenVPN exit immediately, so we create it unset).
// The event is created here first with a SYSTEM-only DACL; OpenVPN runs as
// SYSTEM under the service and can open it, and no other user can signal it.
type runStop struct {
	mu     sync.Mutex
	event  windows.Handle
	closed bool
	stopWG sync.WaitGroup
}

func prepareRunStop() (*runStop, []string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, nil, err
	}
	name := "OpenVPNDesktopStop-" + hex.EncodeToString(b[:])
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)")
	if err != nil {
		return nil, nil, err
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, nil, err
	}
	h, err := windows.CreateEvent(sa, 1, 0, namePtr)
	if err != nil {
		// CreateEvent can return a valid handle together with
		// ERROR_ALREADY_EXISTS; do not leak it on the error path.
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, nil, fmt.Errorf("create the OpenVPN stop event: %w", err)
	}
	return &runStop{event: h}, []string{"--service", name, "0"}, nil
}

func (r *runStop) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.mu.Unlock()
	// Wait for an in-flight Stop before closing the event it may be signaling.
	r.stopWG.Wait()
	r.mu.Lock()
	h := r.event
	r.event = 0
	r.mu.Unlock()
	if h != 0 {
		_ = windows.CloseHandle(h)
	}
}

// Stop signals the stop event, waits about five seconds for OpenVPN to exit,
// and only then force-kills the process tree.
func (r *runStop) Stop(cmd *exec.Cmd, mgmtAddr, mgmtPass string, done <-chan struct{}) {
	_ = mgmtAddr
	_ = mgmtPass
	if cmd == nil || cmd.Process == nil {
		return
	}
	var h windows.Handle
	if r != nil {
		r.mu.Lock()
		if r.closed {
			r.mu.Unlock()
			return
		}
		h = r.event
		r.stopWG.Add(1)
		r.mu.Unlock()
		defer r.stopWG.Done()
	}
	if h != 0 {
		_ = windows.SetEvent(h)
	}
	timer := time.NewTimer(5 * time.Second)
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
	forceKillTree(cmd.Process.Pid)
	_ = cmd.Process.Kill()
}

// stateDirOwnedByRoot is replaced by the explicit owner check in
// ensureSecureStateDir on Windows.
func stateDirOwnedByRoot(os.FileInfo) bool { return true }
