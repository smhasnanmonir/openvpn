//go:build windows

package serviceproto

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const defaultPipeName = `\\.\pipe\OpenVPNDesktopHelper`

// pipeName is a variable so package tests can use a unique pipe in parallel
// with an installed service.
var pipeName = defaultPipeName

// ProcessUserSID returns the current process user's SID string (used by
// tests building Config values; production installers pass the GUI user SID
// explicitly).
func ProcessUserSID() (string, error) { return currentUserSID() }

func currentUserSID() (string, error) {
	tok, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	if tok.User.Sid == nil {
		return "", errors.New("the process token has no user SID")
	}
	return tok.User.Sid.String(), nil
}

type pipeListener struct {
	name      string
	sd        *windows.SECURITY_DESCRIPTOR
	stopEvent windows.Handle

	mu        sync.Mutex
	pending   windows.Handle
	cur       windows.Handle
	closed    bool
	accepting int
}

// Listen creates the helper named pipe with a DACL allowing SYSTEM plus the
// installing user's SID (with only the pipe read/write/query rights needed).
// The first instance uses FILE_FLAG_FIRST_PIPE_INSTANCE so a user-level
// process that squatted the pipe name makes startup fail instead of silently
// taking connections. A pre-v2 config without UserSID is rejected instead of
// falling back to a SYSTEM-only DACL.
func Listen(cfg Config) (net.Listener, error) {
	if cfg.UserSID == "" {
		return nil, errors.New("the service configuration has no userSID (pre-v2 install); reinstall the helper")
	}
	sddl := "D:P(A;;FA;;;SY)(A;;0x12019b;;;" + cfg.UserSID + ")"
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, fmt.Errorf("build the helper pipe ACL: %w", err)
	}
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	name := pipeName
	if cfg.Endpoint != "" {
		name = cfg.Endpoint
	}
	l := &pipeListener{name: name, sd: sd, stopEvent: stop}
	h, err := l.newInstance(true)
	if err != nil {
		_ = windows.CloseHandle(stop)
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return nil, fmt.Errorf("another process is already listening on %s; refusing to start", l.name)
		}
		return nil, fmt.Errorf("create the helper pipe: %w", err)
	}
	l.pending = h
	return l, nil
}

func (l *pipeListener) newInstance(first bool) (windows.Handle, error) {
	flags := uint32(windows.PIPE_ACCESS_DUPLEX | windows.FILE_FLAG_OVERLAPPED)
	if first {
		flags |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	sa := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: l.sd,
	}
	namePtr, err := windows.UTF16PtrFromString(l.name)
	if err != nil {
		return 0, err
	}
	return windows.CreateNamedPipe(namePtr, flags,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		16, 64*1024, 64*1024, 0, sa)
}

func (l *pipeListener) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

func (l *pipeListener) maybeCloseStopLocked() {
	if l.closed && l.accepting == 0 && l.stopEvent != 0 {
		h := l.stopEvent
		l.stopEvent = 0
		_ = windows.CloseHandle(h)
	}
}

func (l *pipeListener) nextInstance() (windows.Handle, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return 0, net.ErrClosed
	}
	if h := l.pending; h != 0 {
		l.pending = 0
		l.mu.Unlock()
		return h, nil
	}
	l.mu.Unlock()
	for {
		h, err := l.newInstance(false)
		if err == nil {
			return h, nil
		}
		if errors.Is(err, windows.ERROR_PIPE_BUSY) {
			if l.isClosed() {
				return 0, net.ErrClosed
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if l.isClosed() {
			return 0, net.ErrClosed
		}
		return 0, fmt.Errorf("create the helper pipe: %w", err)
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, net.ErrClosed
	}
	l.accepting++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.accepting--
		l.maybeCloseStopLocked()
		l.mu.Unlock()
	}()
	for {
		h, err := l.nextInstance()
		if err != nil {
			return nil, err
		}
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			_ = windows.CloseHandle(h)
			return nil, net.ErrClosed
		}
		l.cur = h
		stopEvent := l.stopEvent
		l.mu.Unlock()

		ev, err := windows.CreateEvent(nil, 1, 0, nil)
		if err != nil {
			l.clearCur(h)
			_ = windows.CloseHandle(h)
			return nil, err
		}
		var ov windows.Overlapped
		ov.HEvent = ev
		connected := false
		err = windows.ConnectNamedPipe(h, &ov)
		switch {
		case err == nil:
			connected = true
		case errors.Is(err, windows.ERROR_PIPE_CONNECTED):
			connected = true
		case errors.Is(err, windows.ERROR_IO_PENDING):
			idx, werr := windows.WaitForMultipleObjects([]windows.Handle{ev, stopEvent}, false, windows.INFINITE)
			if werr == nil && idx == windows.WAIT_OBJECT_0 {
				var n uint32
				if gerr := windows.GetOverlappedResult(h, &ov, &n, false); gerr == nil {
					connected = true
				}
			} else {
				_ = windows.CancelIoEx(h, &ov)
				// Wait for the cancelled overlapped operation to complete
				// before reusing or discarding ov/the event handle.
				var n uint32
				_ = windows.GetOverlappedResult(h, &ov, &n, true)
			}
		}
		_ = windows.CloseHandle(ev)

		if !connected {
			closed := l.isClosed()
			l.clearCur(h)
			_ = windows.CloseHandle(h)
			if closed {
				return nil, net.ErrClosed
			}
			continue
		}
		// Keep a spare listening instance available so a client dialing
		// while the handler starts never sees "file not found".
		if next, nerr := l.newInstance(false); nerr == nil {
			l.mu.Lock()
			if l.closed {
				l.mu.Unlock()
				_ = windows.CloseHandle(next)
			} else if l.pending == 0 {
				l.pending = next
				l.mu.Unlock()
			} else {
				l.mu.Unlock()
				_ = windows.CloseHandle(next)
			}
		}
		l.mu.Lock()
		closed := l.closed
		if l.cur == h {
			l.cur = 0
		}
		l.mu.Unlock()
		if closed {
			_ = windows.CloseHandle(h)
			return nil, net.ErrClosed
		}
		return newPipeConn(h, l.name)
	}
}

func (l *pipeListener) clearCur(h windows.Handle) {
	l.mu.Lock()
	if l.cur == h {
		l.cur = 0
	}
	l.mu.Unlock()
}

func (l *pipeListener) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	pending := l.pending
	l.pending = 0
	stop := l.stopEvent
	l.mu.Unlock()
	if stop != 0 {
		_ = windows.SetEvent(stop)
	}
	if pending != 0 {
		_ = windows.CloseHandle(pending)
	}
	l.mu.Lock()
	l.maybeCloseStopLocked()
	l.mu.Unlock()
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr(l.name) }

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

// pipeConn is a full-duplex named pipe connection. Reads and writes use
// separate *os.File values backed by duplicated handles to the same pipe
// instance: Go's Windows poll.FD tracks a per-File offset updated by both
// Read and Write, so concurrent reading (service events) and writing (stop
// message) through a single *os.File is a data race under -race even though
// the pipe is duplex. Separate os.File values keep the concurrent operations
// race-free.
type pipeConn struct {
	r         *os.File
	w         *os.File
	addr      pipeAddr
	closeOnce sync.Once
	closeErr  error
}

func newPipeConn(h windows.Handle, name string) (net.Conn, error) {
	proc := windows.CurrentProcess()
	var dup windows.Handle
	if err := windows.DuplicateHandle(proc, h, proc, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("duplicate the helper pipe handle: %w", err)
	}
	return &pipeConn{
		r:    os.NewFile(uintptr(h), name),
		w:    os.NewFile(uintptr(dup), name),
		addr: pipeAddr(name),
	}, nil
}

func (c *pipeConn) Read(b []byte) (int, error)  { return c.r.Read(b) }
func (c *pipeConn) Write(b []byte) (int, error) { return c.w.Write(b) }
func (c *pipeConn) Close() error {
	c.closeOnce.Do(func() {
		rerr := c.r.Close()
		werr := c.w.Close()
		if rerr != nil {
			c.closeErr = rerr
		} else {
			c.closeErr = werr
		}
	})
	return c.closeErr
}

func (c *pipeConn) LocalAddr() net.Addr  { return c.addr }
func (c *pipeConn) RemoteAddr() net.Addr { return c.addr }

func (c *pipeConn) SetDeadline(t time.Time) error {
	return errors.Join(c.r.SetDeadline(t), c.w.SetDeadline(t))
}
func (c *pipeConn) SetReadDeadline(t time.Time) error  { return c.r.SetReadDeadline(t) }
func (c *pipeConn) SetWriteDeadline(t time.Time) error { return c.w.SetWriteDeadline(t) }

func dialPipe(ctx context.Context, name string) (net.Conn, error) {
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	// The service keeps a spare instance ready; allow a short retry window
	// for FILE_NOT_FOUND while a service is starting.
	deadline := time.Now().Add(750 * time.Millisecond)
	for {
		h, err := windows.CreateFile(namePtr, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil {
			return newPipeConn(h, name)
		}
		if errors.Is(err, windows.ERROR_PIPE_BUSY) || (errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && time.Now().Before(deadline)) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(25 * time.Millisecond):
				continue
			}
		}
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil, fmt.Errorf("the helper service is not running (the installed helper may be an older version); update the privileged helper: %w", err)
		}
		return nil, fmt.Errorf("connect to the helper service pipe: %w", err)
	}
}

func dialTransport(ctx context.Context, cfg Config) (net.Conn, error) {
	name := pipeName
	if cfg.Endpoint != "" {
		name = cfg.Endpoint
	}
	return dialPipe(ctx, name)
}
