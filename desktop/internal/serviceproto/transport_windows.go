//go:build windows

package serviceproto

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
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
		return newPipeConn(h, l.name, true)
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

// pipeConn is a full-duplex named pipe connection built directly on an
// overlapped HANDLE (the pipe is created/opened with FILE_FLAG_OVERLAPPED).
// It deliberately avoids os.File: Go's Windows poll.FD updates a shared offset
// field in both Read and Write, so concurrent reading and writing through one
// *os.File is a data race even though the pipe itself is duplex.
//
// Each direction has its own OVERLAPPED, manual-reset event and mutex, so a
// Read and a Write can be in flight at the same time without sharing state.
// Deadlines are checked by waiting in short bounded slices, which lets
// SetDeadline/SetReadDeadline/SetWriteDeadline take effect while an operation
// is blocked.
type pipeConn struct {
	h      windows.Handle
	addr   pipeAddr
	server bool

	readMu  sync.Mutex
	writeMu sync.Mutex

	ovRead  windows.Overlapped
	ovWrite windows.Overlapped
	evRead  windows.Handle
	evWrite windows.Handle
	evClose windows.Handle

	deadlineMu    sync.Mutex
	readDeadline  time.Time
	writeDeadline time.Time

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

const pipeWaitSlice = 25 * time.Millisecond

func newPipeConn(h windows.Handle, name string, server bool) (net.Conn, error) {
	evRead, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, fmt.Errorf("create the pipe read event: %w", err)
	}
	evWrite, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		_ = windows.CloseHandle(evRead)
		return nil, fmt.Errorf("create the pipe write event: %w", err)
	}
	evClose, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		_ = windows.CloseHandle(evRead)
		_ = windows.CloseHandle(evWrite)
		return nil, fmt.Errorf("create the pipe close event: %w", err)
	}
	return &pipeConn{
		h:       h,
		addr:    pipeAddr(name),
		server:  server,
		evRead:  evRead,
		evWrite: evWrite,
		evClose: evClose,
	}, nil
}

func pipeTimeoutError(op string) error {
	return &net.OpError{Op: op, Net: "pipe", Err: os.ErrDeadlineExceeded}
}

// boundedWaitMilliseconds returns how long to wait before re-checking the
// deadline, capped at pipeWaitSlice so a newly set or extended deadline is
// observed promptly even while an operation is blocked.
func boundedWaitMilliseconds(deadline time.Time) uint32 {
	wait := pipeWaitSlice
	if !deadline.IsZero() {
		if rem := time.Until(deadline); rem < wait {
			if rem <= 0 {
				return 0
			}
			wait = rem
		}
	}
	ms := (wait + time.Millisecond - 1) / time.Millisecond
	if ms < 1 {
		ms = 1
	}
	if max := pipeWaitSlice / time.Millisecond; ms > max {
		ms = max
	}
	return uint32(ms)
}

func (c *pipeConn) getReadDeadline() time.Time {
	c.deadlineMu.Lock()
	defer c.deadlineMu.Unlock()
	return c.readDeadline
}

func (c *pipeConn) getWriteDeadline() time.Time {
	c.deadlineMu.Lock()
	defer c.deadlineMu.Unlock()
	return c.writeDeadline
}

func (c *pipeConn) SetDeadline(t time.Time) error {
	if c.closed.Load() {
		return net.ErrClosed
	}
	c.deadlineMu.Lock()
	c.readDeadline = t
	c.writeDeadline = t
	c.deadlineMu.Unlock()
	return nil
}

func (c *pipeConn) SetReadDeadline(t time.Time) error {
	if c.closed.Load() {
		return net.ErrClosed
	}
	c.deadlineMu.Lock()
	c.readDeadline = t
	c.deadlineMu.Unlock()
	return nil
}

func (c *pipeConn) SetWriteDeadline(t time.Time) error {
	if c.closed.Load() {
		return net.ErrClosed
	}
	c.deadlineMu.Lock()
	c.writeDeadline = t
	c.deadlineMu.Unlock()
	return nil
}

func (c *pipeConn) abortOverlapped(ov *windows.Overlapped) (uint32, error) {
	_ = windows.CancelIoEx(c.h, ov)
	var n uint32
	err := windows.GetOverlappedResult(c.h, ov, &n, true)
	if err == nil {
		// The operation completed concurrently with the deadline; keep the
		// result instead of discarding transferred bytes.
		return n, nil
	}
	return 0, err
}

// waitOverlapped waits for a submitted overlapped operation to finish, the
// connection to close, or the direction's deadline to expire. On timeout or
// close it cancels the operation and drains it with GetOverlappedResult
// before returning so the OVERLAPPED/event cannot be reused or freed while the
// kernel still references them.
func (c *pipeConn) waitOverlapped(ov *windows.Overlapped, ioEvent windows.Handle, read bool) (uint32, error) {
	for {
		deadline := c.getWriteDeadline()
		if read {
			deadline = c.getReadDeadline()
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			n, err := c.abortOverlapped(ov)
			if err == nil {
				return n, nil
			}
			return 0, os.ErrDeadlineExceeded
		}
		idx, werr := windows.WaitForMultipleObjects(
			[]windows.Handle{ioEvent, c.evClose}, false, boundedWaitMilliseconds(deadline))
		if werr != nil {
			_, _ = c.abortOverlapped(ov)
			return 0, werr
		}
		switch idx {
		case windows.WAIT_OBJECT_0:
			var n uint32
			err := windows.GetOverlappedResult(c.h, ov, &n, false)
			if errors.Is(err, windows.ERROR_IO_INCOMPLETE) {
				continue
			}
			if errors.Is(err, windows.ERROR_MORE_DATA) {
				return n, nil
			}
			return n, err
		case windows.WAIT_OBJECT_0 + 1:
			_, _ = c.abortOverlapped(ov)
			return 0, net.ErrClosed
		case uint32(windows.WAIT_TIMEOUT):
			continue
		default:
			_, _ = c.abortOverlapped(ov)
			return 0, fmt.Errorf("wait for the helper pipe I/O: unexpected wait result %d", idx)
		}
	}
}

func (c *pipeConn) readOnce(b []byte) (uint32, error) {
	if err := windows.ResetEvent(c.evRead); err != nil {
		return 0, err
	}
	c.ovRead = windows.Overlapped{HEvent: c.evRead}
	// The kernel writes into b asynchronously; keep the buffer reachable until
	// the operation is complete.
	defer runtime.KeepAlive(b)
	var n uint32
	err := windows.ReadFile(c.h, b, &n, &c.ovRead)
	if err == nil {
		return n, nil
	}
	if !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	return c.waitOverlapped(&c.ovRead, c.evRead, true)
}

func (c *pipeConn) writeOnce(b []byte) (uint32, error) {
	if err := windows.ResetEvent(c.evWrite); err != nil {
		return 0, err
	}
	c.ovWrite = windows.Overlapped{HEvent: c.evWrite}
	defer runtime.KeepAlive(b)
	var n uint32
	err := windows.WriteFile(c.h, b, &n, &c.ovWrite)
	if err == nil {
		return n, nil
	}
	if !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	return c.waitOverlapped(&c.ovWrite, c.evWrite, false)
}

func mapPipeReadError(err error) (error, bool) {
	if errors.Is(err, windows.ERROR_BROKEN_PIPE) ||
		errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) ||
		errors.Is(err, windows.ERROR_NO_DATA) ||
		errors.Is(err, windows.ERROR_HANDLE_EOF) {
		return io.EOF, true
	}
	return err, false
}

func (c *pipeConn) Read(b []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	if len(b) == 0 {
		return 0, nil
	}
	if dl := c.getReadDeadline(); !dl.IsZero() && !time.Now().Before(dl) {
		return 0, pipeTimeoutError("read")
	}
	n, err := c.readOnce(b)
	if err != nil {
		if c.closed.Load() {
			return 0, net.ErrClosed
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return 0, pipeTimeoutError("read")
		}
		if mapped, ok := mapPipeReadError(err); ok {
			return 0, mapped
		}
		return 0, err
	}
	if n == 0 {
		return 0, io.EOF
	}
	return int(n), nil
}

func (c *pipeConn) Write(b []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	if len(b) == 0 {
		return 0, nil
	}
	written := 0
	for written < len(b) {
		if c.closed.Load() {
			return written, net.ErrClosed
		}
		if dl := c.getWriteDeadline(); !dl.IsZero() && !time.Now().Before(dl) {
			return written, pipeTimeoutError("write")
		}
		n, err := c.writeOnce(b[written:])
		written += int(n)
		if err != nil {
			if c.closed.Load() {
				return written, net.ErrClosed
			}
			if errors.Is(err, os.ErrDeadlineExceeded) {
				return written, pipeTimeoutError("write")
			}
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

// Close is idempotent. It wakes any blocked Read/Write, cancels their
// overlapped I/O, waits for them to drain, and only then releases the handle
// and event objects so there is no use-after-close of kernel handles.
func (c *pipeConn) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		_ = windows.SetEvent(c.evClose)
		_ = windows.CancelIoEx(c.h, nil)
		c.readMu.Lock()
		c.readMu.Unlock()
		c.writeMu.Lock()
		c.writeMu.Unlock()
		if c.server {
			_ = windows.DisconnectNamedPipe(c.h)
		}
		if err := windows.CloseHandle(c.h); err != nil {
			c.closeErr = err
		}
		_ = windows.CloseHandle(c.evRead)
		_ = windows.CloseHandle(c.evWrite)
		_ = windows.CloseHandle(c.evClose)
	})
	return c.closeErr
}

func (c *pipeConn) LocalAddr() net.Addr  { return c.addr }
func (c *pipeConn) RemoteAddr() net.Addr { return c.addr }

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
			return newPipeConn(h, name, false)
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
