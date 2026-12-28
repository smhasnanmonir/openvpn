//go:build windows

package serviceproto

import (
	"context"
	"fmt"
	"io"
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
