package helper

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type lockHeldError struct {
	pid int
	uid int
}

func (e *lockHeldError) Error() string {
	return fmt.Sprintf("session lock is held by pid %d", e.pid)
}

func sessionLockPaths() (lockPath, ownerPath string) {
	return filepath.Join(StateDir, "session.lock"), filepath.Join(StateDir, "session.owner")
}

func readLockOwner(path string) (int, int) {
	for attempt := 0; attempt < 20; attempt++ {
		data, err := os.ReadFile(path)
		if err == nil {
			fields := strings.Fields(string(data))
			if len(fields) >= 2 {
				pid, perr := strconv.Atoi(fields[0])
				uid, uerr := strconv.Atoi(fields[1])
				if perr == nil && uerr == nil {
					return pid, uid
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	return 0, -1
}

// sessionLock owns the OS file lock on the state directory. The file is also
// passed to OpenVPN (cmd.ExtraFiles on Unix) so the lock stays held if the
// helper process dies while OpenVPN survives.
type sessionLock struct {
	file *os.File
	once sync.Once
}

// Release unlocks and closes the lock file. It is safe to call more than once.
func (l *sessionLock) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.file != nil {
			_ = unlockFile(l.file)
			_ = l.file.Close()
		}
	})
}

// acquireSessionLock refuses a second concurrent session. The lock is an OS
// file lock (flock on Unix, LockFileEx on Windows) held for the life of the
// run process, so the kernel releases it automatically if the helper dies
// instead of relying on a reusable pid.
func acquireSessionLock(ownerUID int) (*sessionLock, error) {
	lock, err := acquireSessionLockFile(ownerUID)
	if err == nil {
		return lock, nil
	}
	var held *lockHeldError
	if errors.As(err, &held) {
		return nil, fmt.Errorf("another OpenVPN Desktop session is already active (pid %d)", held.pid)
	}
	return nil, err
}

// acquireSessionLockForCleanup takes the session lock for `run --cleanup`. Any
// live session refuses cleanup, even when its recorded uid matches the caller:
// removing the table or DNS state of an active session would tear it down.
func acquireSessionLockForCleanup(uid int) (*sessionLock, error) {
	lock, err := acquireSessionLockFile(uid)
	if err == nil {
		return lock, nil
	}
	var held *lockHeldError
	if errors.As(err, &held) {
		return nil, fmt.Errorf("a session is active (pid %d); refusing to clean up", held.pid)
	}
	return nil, err
}

func acquireSessionLockFile(ownerUID int) (*sessionLock, error) {
	lockPath, ownerPath := sessionLockPaths()
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := tryLockFileExclusive(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !ok {
		_ = f.Close()
		pid, uid := readLockOwner(ownerPath)
		return nil, &lockHeldError{pid: pid, uid: uid}
	}
	data := []byte(fmt.Sprintf("%d %d\n", os.Getpid(), ownerUID))
	if err := os.WriteFile(ownerPath, data, 0o600); err != nil {
		_ = unlockFile(f)
		_ = f.Close()
		return nil, err
	}
	return &sessionLock{file: f}, nil
}
