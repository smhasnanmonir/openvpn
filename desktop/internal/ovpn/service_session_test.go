package ovpn

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
)

func serviceSpec(addr string) Spec {
	return Spec{
		Helper: HelperInfo{
			Mode:         PrivilegeService,
			ServiceAddr:  addr,
			ServiceToken: strings.Repeat("a", 64),
			Available:    true,
		},
		Config:   "client\ndev tun\nremote vpn.example.com 1194\n",
		Settings: settings.Default(),
		DataDir:  "",
	}
}

// serveTestMgmt starts a minimal management server on addr. The returned
// listener is closed when the first management connection ends.
func serveTestMgmt(addr, password string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				reader := bufio.NewReader(c)
				_, _ = c.Write([]byte("ENTER PASSWORD:"))
				line, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimSpace(line) != password {
					_, _ = c.Write([]byte("ERROR: bad password\n"))
					return
				}
				_, _ = c.Write([]byte("SUCCESS: password is correct\n"))
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					cmd := strings.TrimSpace(line)
					switch {
					case cmd == "state":
						_, _ = c.Write([]byte(">STATE:1700000000,CONNECTED,SUCCESS,10.8.0.2,203.0.113.5,1194,1194,tun0\nEND\n"))
					default:
						_, _ = c.Write([]byte("SUCCESS: ok\n"))
					}
				}
			}(conn)
		}
	}()
	return ln, nil
}

// TestServiceEarlyErrorIsReturned covers D17: a service error/exit before the
// management dial finishes must be surfaced immediately with its text.
func TestServiceEarlyErrorIsReturned(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var job serviceproto.Job
		if err := json.NewDecoder(conn).Decode(&job); err != nil {
			return
		}
		_ = json.NewEncoder(conn).Encode(serviceproto.Message{Type: "error", Error: "openvpn not found"})
		_, _ = io.Copy(io.Discard, conn)
	}()
	start := time.Now()
	s, err := Start(context.Background(), serviceSpec(ln.Addr().String()))
	if err == nil {
		s.Stop()
		t.Fatal("expected an error from the service")
	}
	if !strings.Contains(err.Error(), "openvpn not found") {
		t.Fatalf("service error text was not surfaced: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("service error took %v to surface", elapsed)
	}
}

// TestServiceStopWaitsForExitMessage covers D18 and D42.
func TestServiceStopWaitsForExitMessage(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	stopSeen := make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		dec := json.NewDecoder(conn)
		var job serviceproto.Job
		if err := dec.Decode(&job); err != nil {
			return
		}
		mgmtLn, err := serveTestMgmt(job.ManagementAddr, job.ManagementPassword)
		if err != nil {
			return
		}
		defer mgmtLn.Close()
		var msg serviceproto.Message
		if err := dec.Decode(&msg); err != nil {
			return
		}
		if msg.Type == "stop" {
			stopSeen <- struct{}{}
		}
		time.Sleep(200 * time.Millisecond)
		_ = json.NewEncoder(conn).Encode(serviceproto.Message{Type: "exit", ExitCode: 0})
		_, _ = io.Copy(io.Discard, conn)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := Start(ctx, serviceSpec(ln.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	// Wait until the session reaches connected via the management interface.
	waitForOVPNState(t, s, model.StateConnected)
	stopAt := time.Now()
	s.Stop()
	if elapsed := time.Since(stopAt); elapsed > 100*time.Millisecond {
		t.Fatalf("Stop blocked for %v", elapsed)
	}
	select {
	case <-stopSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("service did not receive the stop message")
	}
	sawExit := false
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-s.Events():
			if !ok {
				goto done
			}
			if ev.Kind == EventExited {
				sawExit = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for the service exit")
		}
	}
done:
	if !sawExit {
		t.Fatal("EventExited was not delivered")
	}
	if elapsed := time.Since(stopAt); elapsed < 150*time.Millisecond {
		t.Fatalf("events closed after %v, before the service confirmed exit", elapsed)
	}
}

func TestServiceStopTimeoutSurfacesError(t *testing.T) {
	oldWait := serviceStopWait
	serviceStopWait = 80 * time.Millisecond
	defer func() { serviceStopWait = oldWait }()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		dec := json.NewDecoder(conn)
		var job serviceproto.Job
		if err := dec.Decode(&job); err != nil {
			return
		}
		mgmtLn, err := serveTestMgmt(job.ManagementAddr, job.ManagementPassword)
		if err != nil {
			return
		}
		defer mgmtLn.Close()
		var msg serviceproto.Message
		_ = dec.Decode(&msg)
		// Intentionally never send "exit".
		_, _ = io.Copy(io.Discard, conn)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := Start(ctx, serviceSpec(ln.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	waitForOVPNState(t, s, model.StateConnected)
	s.Stop()
	gotErr := false
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-s.Events():
			if !ok {
				if !gotErr {
					t.Fatal("expected a could-not-stop error")
				}
				return
			}
			if ev.Kind == EventExited && strings.HasPrefix(ev.Error, ErrStopTimeout.Error()) {
				gotErr = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for stop timeout")
		}
	}
}

func TestServiceStartCancelWaitsForStop(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	stopSeen := make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		dec := json.NewDecoder(conn)
		var job serviceproto.Job
		if err := dec.Decode(&job); err != nil {
			return
		}
		var msg serviceproto.Message
		if err := dec.Decode(&msg); err == nil && msg.Type == "stop" {
			stopSeen <- struct{}{}
		}
		time.Sleep(150 * time.Millisecond)
		_ = json.NewEncoder(conn).Encode(serviceproto.Message{Type: "exit", ExitCode: 0})
		_, _ = io.Copy(io.Discard, conn)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	s, err := Start(ctx, serviceSpec(ln.Addr().String()))
	if err == nil {
		s.Stop()
		t.Fatal("expected a context error")
	}
	elapsed := time.Since(start)
	select {
	case <-stopSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("service did not receive a stop message")
	}
	if elapsed < 150*time.Millisecond {
		t.Fatalf("startService returned after %v without waiting for the service exit", elapsed)
	}
}

func TestSendServiceStopHasWriteDeadline(t *testing.T) {
	old := serviceStopWriteDeadline
	serviceStopWriteDeadline = 80 * time.Millisecond
	defer func() { serviceStopWriteDeadline = old }()
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	s := &Session{
		events:      make(chan Event, 1),
		done:        make(chan struct{}),
		stopped:     make(chan struct{}),
		exitedCh:    make(chan struct{}),
		serviceConn: client,
		serviceEnc:  json.NewEncoder(client),
	}
	start := time.Now()
	s.sendServiceStop()
	elapsed := time.Since(start)
	if elapsed < 50*time.Millisecond {
		t.Fatalf("sendServiceStop did not wait for the deadline: %v", elapsed)
	}
	if elapsed > time.Second {
		t.Fatalf("sendServiceStop ignored its write deadline: %v", elapsed)
	}
}
