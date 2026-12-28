package helper

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// acquireSessionLock refuses a second concurrent session. The lock is an OS
// file lock (flock on Unix, LockFileEx on Windows) held for the life of the
// run process, so the kernel releases it automatically if the helper dies
// instead of relying on a reusable pid.
func acquireSessionLock(ownerUID int) (func(), error) {
	release, err := acquireSessionLockFile(ownerUID)
	if err == nil {
		return release, nil
	}
	var held *lockHeldError
	if errors.As(err, &held) {
		return nil, fmt.Errorf("another OpenVPN Desktop session is already active (pid %d)", held.pid)
	}
	return nil, err
}

// acquireSessionLockForCleanup takes the session lock for `run --cleanup`. A
// live session is refused with "a session is active" unless its recorded uid
// matches the invoking uid.
func acquireSessionLockForCleanup(uid int) (func(), error) {
	release, err := acquireSessionLockFile(uid)
	if err == nil {
		return release, nil
	}
	var held *lockHeldError
	if errors.As(err, &held) {
		if held.uid == uid {
			return func() {}, nil
		}
		return nil, fmt.Errorf("a session is active (pid %d, uid %d); refusing to clean up while it is running", held.pid, held.uid)
	}
	return nil, err
}

func acquireSessionLockFile(ownerUID int) (func(), error) {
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
	released := false
	return func() {
		if released {
			return
		}
		released = true
		_ = unlockFile(f)
		_ = f.Close()
	}, nil
}
