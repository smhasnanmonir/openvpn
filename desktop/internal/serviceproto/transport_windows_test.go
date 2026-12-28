//go:build windows

package serviceproto

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// pipeTestSeq makes every test pipe name unique within the process; Windows
// timestamps can be too coarse to distinguish rapid successive tests.
var pipeTestSeq atomic.Uint64

func testPipe(t *testing.T) string {
	t.Helper()
	old := pipeName
	pipeName = fmt.Sprintf(`\\.\pipe\OpenVPNDesktopHelperTest-%d-%d-%d`, os.Getpid(), time.Now().UnixNano(), pipeTestSeq.Add(1))
	t.Cleanup(func() { pipeName = old })
	return pipeName
}

func TestPipeTransportAndHandshake(t *testing.T) {
	testPipe(t)
	token, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Addr: ListenAddr, Token: token, UserSID: sid}
	ln, err := Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srvErr := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			srvErr <- err
			return
		}
		defer c.Close()
		if err := ServerHandshake(c, token); err != nil {
			srvErr <- err
			return
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(c, buf); err != nil {
			srvErr <- err
			return
		}
		if string(buf) != "ping" {
			srvErr <- fmt.Errorf("server read %q", buf)
			return
		}
		_, err = c.Write([]byte("pong"))
		srvErr <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := Dial(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "pong" {
		t.Fatalf("client read %q", buf)
	}
	select {
	case err := <-srvErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server timed out")
	}
}

func TestPipeSquatterRejected(t *testing.T) {
	name := testPipe(t)
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateNamedPipe(namePtr, windows.PIPE_ACCESS_DUPLEX,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT,
		1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	token, _ := NewToken()
	sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := Listen(Config{Addr: ListenAddr, Token: token, UserSID: sid})
	if err != nil {
		if !strings.Contains(err.Error(), "already listening") {
			t.Fatalf("unexpected Listen error: %v", err)
		}
		return
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		_, err := ln.Accept()
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Listen accepted a squatted pipe name")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Accept did not return on a squatted pipe name")
	}
}

func TestDialWhenServiceNotRunning(t *testing.T) {
	testPipe(t)
	token, _ := NewToken()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := Dial(ctx, Config{Addr: ListenAddr, Token: token}); err == nil {
		t.Fatal("Dial succeeded without a listener")
	}
}

func TestListenRejectsPreV2ConfigWithoutUserSID(t *testing.T) {
	testPipe(t)
	token, _ := NewToken()
	if _, err := Listen(Config{Addr: ListenAddr, Token: token}); err == nil || !strings.Contains(err.Error(), "reinstall the helper") {
		t.Fatalf("Listen without userSID = %v, want reinstall-the-helper error", err)
	}
}

// newTestPipePair creates a connected client/server pipe pair using the raw
// test transport (no protocol handshake).
func newTestPipePair(t *testing.T) (client, server net.Conn) {
	t.Helper()
	testPipe(t)
	sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Addr: ListenAddr, Token: "test-token", UserSID: sid}
	ln, err := Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	type acceptResult struct {
		conn net.Conn
		err  error
	}
	accepted := make(chan acceptResult, 1)
	go func() {
		c, err := ln.Accept()
		accepted <- acceptResult{c, err}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client, err = dialTransport(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	select {
	case res := <-accepted:
		if res.err != nil {
			t.Fatal(res.err)
		}
		server = res.conn
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Accept")
	}
	t.Cleanup(func() { _ = server.Close() })
	return client, server
}

type pipeIOResult struct {
	n       int
	err     error
	elapsed time.Duration
}

func asyncRead(c net.Conn, b []byte) <-chan pipeIOResult {
	ch := make(chan pipeIOResult, 1)
	go func() {
		start := time.Now()
		n, err := c.Read(b)
		ch <- pipeIOResult{n: n, err: err, elapsed: time.Since(start)}
	}()
	return ch
}

func asyncWrite(c net.Conn, b []byte) <-chan pipeIOResult {
	ch := make(chan pipeIOResult, 1)
	go func() {
		start := time.Now()
		n, err := c.Write(b)
		ch <- pipeIOResult{n: n, err: err, elapsed: time.Since(start)}
	}()
	return ch
}

func awaitPipeIO(t *testing.T, ch <-chan pipeIOResult, within time.Duration) pipeIOResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(within):
		t.Fatalf("pipe I/O did not complete within %v", within)
		return pipeIOResult{}
	}
}

func TestPipeConcurrentReadWrite(t *testing.T) {
	client, server := newTestPipePair(t)
	clientBuf := make([]byte, 8)
	serverBuf := make([]byte, 8)
	clientRead := asyncRead(client, clientBuf)
	serverRead := asyncRead(server, serverBuf)
	// Let both reads block before any write starts.
	time.Sleep(60 * time.Millisecond)
	if _, err := client.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, err := server.Write([]byte("pong")); err != nil {
		t.Fatal(err)
	}
	res := awaitPipeIO(t, clientRead, 2*time.Second)
	if res.err != nil || string(clientBuf[:res.n]) != "pong" {
		t.Fatalf("client read = %q, %v; want pong", clientBuf[:res.n], res.err)
	}
	res = awaitPipeIO(t, serverRead, 2*time.Second)
	if res.err != nil || string(serverBuf[:res.n]) != "ping" {
		t.Fatalf("server read = %q, %v; want ping", serverBuf[:res.n], res.err)
	}
}

func TestPipeWriteDeadlineToNonReadingPeer(t *testing.T) {
	_, server := newTestPipePair(t)
	if err := server.SetWriteDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatalf("SetWriteDeadline failed: %v", err)
	}
	res := awaitPipeIO(t, asyncWrite(server, make([]byte, 1<<20)), 3*time.Second)
	if res.err == nil {
		t.Fatal("1 MiB write to a non-reading peer succeeded")
	}
	if !errors.Is(res.err, os.ErrDeadlineExceeded) {
		t.Fatalf("write error = %v, want os.ErrDeadlineExceeded", res.err)
	}
	var ne net.Error
	if !errors.As(res.err, &ne) || !ne.Timeout() {
		t.Fatalf("write error %v is not a net.Error timeout", res.err)
	}
	if res.n >= 1<<20 {
		t.Fatalf("write reported %d bytes despite timing out", res.n)
	}
	if res.elapsed < 250*time.Millisecond || res.elapsed > 2*time.Second {
		t.Fatalf("write timed out after %v, want about 300ms", res.elapsed)
	}
}

func TestPipeReadDeadlineAndExtension(t *testing.T) {
	client, server := newTestPipePair(t)
	if err := client.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatalf("SetReadDeadline failed: %v", err)
	}
	buf := make([]byte, 5)
	res := awaitPipeIO(t, asyncRead(client, buf), 2*time.Second)
	if !errors.Is(res.err, os.ErrDeadlineExceeded) {
		t.Fatalf("read error = %v, want os.ErrDeadlineExceeded", res.err)
	}
	var ne net.Error
	if !errors.As(res.err, &ne) || !ne.Timeout() {
		t.Fatalf("read error %v is not a net.Error timeout", res.err)
	}
	if res.elapsed < 120*time.Millisecond || res.elapsed > 2*time.Second {
		t.Fatalf("read timed out after %v, want about 150ms", res.elapsed)
	}

	// A deadline extended while the read is already blocked must take effect.
	if err := client.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	extBuf := make([]byte, 5)
	readCh := asyncRead(client, extBuf)
	time.Sleep(50 * time.Millisecond)
	if err := client.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond) // past the original deadline
	if _, err := server.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	res = awaitPipeIO(t, readCh, 2*time.Second)
	if res.err != nil || string(extBuf[:res.n]) != "hello" {
		t.Fatalf("extended read = %q, %v; want hello", extBuf[:res.n], res.err)
	}
}

func TestPipeCloseUnblocksReadAndWrite(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		client, _ := newTestPipePair(t)
		readCh := asyncRead(client, make([]byte, 16))
		time.Sleep(60 * time.Millisecond)
		start := time.Now()
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		res := awaitPipeIO(t, readCh, 2*time.Second)
		if !errors.Is(res.err, net.ErrClosed) {
			t.Fatalf("blocked read returned %v, want net.ErrClosed", res.err)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("Close took %v to unblock the read", time.Since(start))
		}
		if err := client.Close(); err != nil {
			t.Fatalf("second Close failed: %v", err)
		}
	})
	t.Run("write", func(t *testing.T) {
		client, _ := newTestPipePair(t)
		writeCh := asyncWrite(client, make([]byte, 1<<20))
		time.Sleep(100 * time.Millisecond)
		select {
		case res := <-writeCh:
			t.Fatalf("write to non-reading peer finished before Close: n=%d err=%v", res.n, res.err)
		default:
		}
		start := time.Now()
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		res := awaitPipeIO(t, writeCh, 2*time.Second)
		if !errors.Is(res.err, net.ErrClosed) {
			t.Fatalf("blocked write returned %v, want net.ErrClosed", res.err)
		}
		if time.Since(start) > 2*time.Second {
			t.Fatalf("Close took %v to unblock the write", time.Since(start))
		}
	})
}

func TestPipeUsableAfterTimeout(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		client, server := newTestPipePair(t)
		if err := client.SetReadDeadline(time.Now().Add(80 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		res := awaitPipeIO(t, asyncRead(client, make([]byte, 5)), 2*time.Second)
		if !errors.Is(res.err, os.ErrDeadlineExceeded) {
			t.Fatalf("read error = %v, want os.ErrDeadlineExceeded", res.err)
		}
		if err := client.SetReadDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		if _, err := server.Write([]byte("after")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 5)
		res = awaitPipeIO(t, asyncRead(client, buf), 2*time.Second)
		if res.err != nil || string(buf[:res.n]) != "after" {
			t.Fatalf("read after timeout = %q, %v; want after", buf[:res.n], res.err)
		}
	})
	t.Run("write", func(t *testing.T) {
		client, server := newTestPipePair(t)
		if err := server.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		res := awaitPipeIO(t, asyncWrite(server, make([]byte, 1<<20)), 3*time.Second)
		if !errors.Is(res.err, os.ErrDeadlineExceeded) {
			t.Fatalf("write error = %v, want os.ErrDeadlineExceeded", res.err)
		}
		// Confirm a fresh write after the timeout still reaches the peer
		// after draining whatever partial bytes the timed-out write left.
		drained := make(chan error, 1)
		go func() {
			_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
			buf := make([]byte, 4096)
			var tail []byte
			for {
				n, err := client.Read(buf)
				if err != nil {
					drained <- err
					return
				}
				tail = append(tail, buf[:n]...)
				if len(tail) > 6 {
					tail = tail[len(tail)-6:]
				}
				if string(tail) == "TAIL!!" {
					drained <- nil
					return
				}
			}
		}()
		if err := server.SetWriteDeadline(time.Time{}); err != nil {
			t.Fatal(err)
		}
		writeCh := asyncWrite(server, []byte("TAIL!!"))
		select {
		case err := <-drained:
			if err != nil {
				t.Fatalf("drain after write timeout: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("fresh write after write timeout did not reach the peer")
		}
		res = awaitPipeIO(t, writeCh, 2*time.Second)
		if res.err != nil {
			t.Fatalf("fresh write after timeout failed: %v", res.err)
		}
	})
}

func TestPipePeerCloseReturnsEOF(t *testing.T) {
	client, server := newTestPipePair(t)
	buf := make([]byte, 8)
	readCh := asyncRead(client, buf)
	time.Sleep(60 * time.Millisecond)
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	res := awaitPipeIO(t, readCh, 2*time.Second)
	if !errors.Is(res.err, io.EOF) {
		t.Fatalf("blocked read after peer Close = %v, want io.EOF", res.err)
	}
	res = awaitPipeIO(t, asyncRead(client, buf), 2*time.Second)
	if !errors.Is(res.err, io.EOF) {
		t.Fatalf("fresh read after peer Close = %v, want io.EOF", res.err)
	}
}

func TestPipeListenerCloseUnblocksAccept(t *testing.T) {
	testPipe(t)
	token, _ := NewToken()
	sid, _ := currentUserSID()
	ln, err := Listen(Config{Addr: ListenAddr, Token: token, UserSID: sid})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := ln.Accept()
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Accept succeeded on a closed listener")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not unblock Accept")
	}
}
