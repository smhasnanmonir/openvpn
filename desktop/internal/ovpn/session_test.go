package ovpn

import (
	"bufio"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/fakeovpn"
	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "run" && os.Getenv("OVPN_TEST_FAKE_HELPER") == "1" {
		os.Exit(fakeovpn.Main(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func fakeSessionSpec(t *testing.T) Spec {
	t.Helper()
	t.Setenv("OVPN_TEST_FAKE_HELPER", "1")
	return Spec{
		Helper:   HelperInfo{Path: os.Args[0], Mode: PrivilegeDirect, Available: true, Detail: "fake helper"},
		Config:   "client\ndev tun\nremote vpn.example.com 1194\n",
		Settings: settings.Default(),
		DataDir:  t.TempDir(),
	}
}

// TestSessionNaturalExit drives a real Session against the fake helper until
// the process exits, then calls Stop. It covers D1 (done closed) and D2
// (events closed only after readers finish).
func TestSessionNaturalExit(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "exit")
	s, err := Start(context.Background(), fakeSessionSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	sawExit := false
	deadline := time.After(5 * time.Second)
drain:
	for {
		select {
		case ev, ok := <-s.Events():
			if !ok {
				break drain
			}
			if ev.Kind == EventExited {
				sawExit = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for events to close")
		}
	}
	if !sawExit {
		t.Fatal("EventExited was not delivered")
	}
	select {
	case <-s.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done was not closed")
	}
	// Stop after the session already ended must neither panic nor block.
	s.Stop()
}

// TestSessionStop exercises Stop on a running fake helper and requires the
// GUI's stdin EOF flag to be present (D38).
func TestSessionStop(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "stop")
	t.Setenv("FAKE_HELPER_REQUIRE_STDIN_FLAG", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := Start(ctx, fakeSessionSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	waitForOVPNState(t, s, model.StateConnected)
	s.Stop()
	drainSession(t, s, 5*time.Second)
}

// TestSessionStopViaStdinEOF verifies that closing the stdin pipe stops the
// helper even when the management SIGTERM is ignored (D38/D39).
func TestSessionStopViaStdinEOF(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "ignore-sigterm")
	t.Setenv("FAKE_HELPER_REQUIRE_STDIN_FLAG", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := Start(ctx, fakeSessionSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	waitForOVPNState(t, s, model.StateConnected)
	s.Stop()
	// stdin EOF exits the fake helper well before stopGracePeriod (10s).
	drainSession(t, s, 3*time.Second)
}

// TestSessionStopTimeoutSurfacesError simulates a root child that cannot be
// killed and verifies the session ends with a "could not stop" error instead
// of blocking forever (D39).
func TestSessionStopTimeoutSurfacesError(t *testing.T) {
	oldGrace, oldKill := stopGracePeriod, killWaitPeriod
	oldKillFn := killProcessFn
	stopGracePeriod, killWaitPeriod = 50*time.Millisecond, 50*time.Millisecond
	killProcessFn = func(*exec.Cmd) {}
	t.Cleanup(func() {
		stopGracePeriod, killWaitPeriod = oldGrace, oldKill
		killProcessFn = oldKillFn
	})
	t.Setenv("FAKE_HELPER_MODE", "ignore-all")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := Start(ctx, fakeSessionSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	waitForOVPNState(t, s, model.StateConnected)
	s.Stop()
	deadline := time.After(3 * time.Second)
	gotStopErr := false
	for {
		select {
		case ev, ok := <-s.Events():
			if !ok {
				goto drained
			}
			if ev.Kind == EventExited && strings.HasPrefix(ev.Error, ErrStopTimeout.Error()) {
				gotStopErr = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for stop failure")
		}
	}
drained:
	if !gotStopErr {
		t.Fatal("expected a could-not-stop EventExited error")
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
}

// TestSessionStartFailureReapsProcess verifies a failed management dial kills
// and reaps the process and removes the plaintext session directory (D40).
func TestSessionStartFailureReapsProcess(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "no-management")
	spec := fakeSessionSpec(t)
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	if s, err := Start(ctx, spec); err == nil {
		s.Stop()
		t.Fatal("expected a start failure")
	}
	sessionsDir := filepath.Join(spec.DataDir, "sessions")
	deadline := time.Now().Add(3 * time.Second)
	for {
		entries, err := os.ReadDir(sessionsDir)
		if err == nil && len(entries) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session directory was not cleaned up: %v (err=%v)", entries, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSweepSessions(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "sessions", "s-old")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(session, "credentials"), []byte("user\nsecret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vault.ovpnx"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SweepSessions(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(session); !os.IsNotExist(err) {
		t.Fatalf("stale session directory still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "vault.ovpnx")); err != nil {
		t.Fatalf("sweep removed the vault: %v", err)
	}
}

func TestOverwriteFileZerosContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(path, []byte("user\npassword\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	overwriteFile(path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range data {
		if b != 0 {
			t.Fatalf("credentials were not overwritten with zeros: %q", data)
		}
	}
}

func TestNetworkWatcherHelpers(t *testing.T) {
	a := hashNetworkEntries([]string{"eth0|aa|up|10.0.0.2/24", "wlan0|bb|up|192.168.1.2/24"})
	b := hashNetworkEntries([]string{"wlan0|bb|up|192.168.1.2/24", "eth0|aa|up|10.0.0.2/24"})
	c := hashNetworkEntries([]string{"eth0|aa|up|10.0.0.3/24", "wlan0|bb|up|192.168.1.2/24"})
	if a != b {
		t.Fatal("network fingerprint must not depend on interface order")
	}
	if a == c {
		t.Fatal("network fingerprint did not change with an address change")
	}
	if sleepJumpDetected(3*time.Second, 3*time.Second, 3*time.Second) {
		t.Fatal("normal elapsed time was treated as a sleep jump")
	}
	if !sleepJumpDetected(3*time.Second, 30*time.Second, 3*time.Second) {
		t.Fatal("sleep jump was not detected")
	}
}

func TestManagementPasswordCheck(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		ln, done := startFakeMgmtServer(t, "secret", true)
		defer close(done)
		defer ln.Close()
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		c, err := newManagementClient(conn, "secret")
		if err != nil {
			conn.Close()
			t.Fatal(err)
		}
		c.Close()
	})
	t.Run("rejected", func(t *testing.T) {
		ln, done := startFakeMgmtServer(t, "secret", false)
		defer close(done)
		defer ln.Close()
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := newManagementClient(conn, "wrong"); err == nil {
			conn.Close()
			t.Fatal("a rejected management password was accepted")
		}
		conn.Close()
	})
}

func TestDialManagementFailsFastOnBadPassword(t *testing.T) {
	ln, done := startFakeMgmtServer(t, "secret", false)
	defer close(done)
	defer ln.Close()
	start := time.Now()
	_, err := DialManagement(context.Background(), ln.Addr().String(), "wrong", 3*time.Second)
	if err == nil {
		t.Fatal("expected an authentication error")
	}
	if !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("unexpected error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("bad management password was retried for %v", elapsed)
	}
}

func TestNetworkWatcherSignalsRestart(t *testing.T) {
	oldInterval, oldFP := networkPollInterval, networkFingerprintFn
	networkPollInterval = 20 * time.Millisecond
	var calls atomic.Int32
	networkFingerprintFn = func() string {
		if calls.Add(1) <= 2 {
			return "fp-1"
		}
		return "fp-2"
	}
	t.Cleanup(func() {
		networkPollInterval = oldInterval
		networkFingerprintFn = oldFP
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	sigCh := make(chan string, 4)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		_, _ = conn.Write([]byte("ENTER PASSWORD:\n"))
		if _, err := reader.ReadString('\n'); err != nil {
			return
		}
		_, _ = conn.Write([]byte("SUCCESS: password is correct\n"))
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.TrimSpace(line)
			if strings.HasPrefix(cmd, "signal ") {
				sigCh <- strings.TrimPrefix(cmd, "signal ")
				_, _ = conn.Write([]byte("SUCCESS: ok\n"))
			} else if cmd == "state" {
				_, _ = conn.Write([]byte("END\n"))
			} else {
				_, _ = conn.Write([]byte("SUCCESS: ok\n"))
			}
		}
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	mgmt, err := newManagementClient(conn, "pw")
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	defer mgmt.Close()
	s := &Session{
		ctx:      context.Background(),
		mgmt:     mgmt,
		events:   make(chan Event, 16),
		done:     make(chan struct{}),
		stopped:  make(chan struct{}),
		exitedCh: make(chan struct{}),
	}
	s.mu.Lock()
	s.connected = true
	s.mu.Unlock()
	s.startNetworkWatcher()
	defer close(s.done)
	select {
	case sig := <-sigCh:
		if sig != "SIGUSR1" {
			t.Fatalf("management signal = %q, want SIGUSR1", sig)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("network change did not send SIGUSR1")
	}
	select {
	case ev := <-s.events:
		if ev.Kind != EventState || ev.State != model.StateReconnecting {
			t.Fatalf("event = %+v, want StateReconnecting", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("network change did not emit StateReconnecting")
	}
}

func startFakeMgmtServer(t *testing.T, password string, accept bool) (net.Listener, chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		_, _ = conn.Write([]byte("ENTER PASSWORD:\n"))
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if !accept || strings.TrimSpace(line) != password {
			_, _ = conn.Write([]byte("ERROR: bad password\n"))
			return
		}
		_, _ = conn.Write([]byte("SUCCESS: password is correct\n"))
		for {
			select {
			case <-done:
				return
			default:
			}
			_ = conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			if _, err := reader.ReadString('\n'); err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					continue
				}
				return
			}
			_, _ = conn.Write([]byte("SUCCESS: ok\n"))
		}
	}()
	return ln, done
}

func waitForOVPNState(t *testing.T, s *Session, want model.VPNState) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-s.Events():
			if !ok {
				t.Fatal("session ended before reaching the expected state")
			}
			if ev.Kind == EventState && ev.State == want {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for state %s", want)
		}
	}
}

func drainSession(t *testing.T, s *Session, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case _, ok := <-s.Events():
			if !ok {
				select {
				case <-s.Done():
				case <-time.After(2 * time.Second):
					t.Fatal("Done was not closed after Events")
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out draining session events")
		}
	}
}
