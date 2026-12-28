package ovpn

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/fakeovpn"
	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Getenv("OVPN_TEST_FAKE_HELPER") == "1" {
		switch os.Args[1] {
		case "run":
			os.Exit(fakeovpn.Main(os.Args[2:]))
		case "version", "--version":
			fmt.Println("dev")
			os.Exit(0)
		}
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
	t.Setenv("FAKE_HELPER_LOG", "AUTH_FAILED final output line")
	s, err := Start(context.Background(), fakeSessionSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	sawExit := false
	sawLog := false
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
			if ev.Kind == EventLog && strings.Contains(ev.Log.Message, "AUTH_FAILED") {
				sawLog = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for events to close")
		}
	}
	if !sawExit {
		t.Fatal("EventExited was not delivered")
	}
	if !sawLog {
		t.Fatal("final output line was lost before Wait (D41/P8)")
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

func TestSessionOldHelperWithoutStdinFlag(t *testing.T) {
	oldCache := helperFeatureCache
	helperFeatureCache = &sync.Map{}
	t.Cleanup(func() { helperFeatureCache = oldCache })
	t.Setenv("FAKE_HELPER_MODE", "stop")
	t.Setenv("FAKE_HELPER_OLD", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := Start(ctx, fakeSessionSpec(t))
	if err != nil {
		t.Fatalf("old helper without the flag failed to start: %v", err)
	}
	waitForOVPNState(t, s, model.StateConnected)
	s.Stop()
	drainSession(t, s, 5*time.Second)
}

func TestSessionRetriesWithoutStdinFlagOnUnknownOption(t *testing.T) {
	oldCache := helperFeatureCache
	helperFeatureCache = &sync.Map{}
	t.Cleanup(func() { helperFeatureCache = oldCache })
	t.Setenv("FAKE_HELPER_MODE", "stop")
	t.Setenv("FAKE_HELPER_OLD", "1")
	record := filepath.Join(t.TempDir(), "launches.txt")
	t.Setenv("FAKE_HELPER_RECORD", record)
	spec := fakeSessionSpec(t)
	// Pretend the probe/cache thought the helper supported the flag; the real
	// run must fail with unknown option and retry once without it.
	helperFeatureCache.Store(helperFeatureKey(spec.Helper.Path), true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := Start(ctx, spec)
	if err != nil {
		t.Fatalf("retry without --exit-on-stdin-eof did not succeed: %v", err)
	}
	waitForOVPNState(t, s, model.StateConnected)
	s.Stop()
	drainSession(t, s, 5*time.Second)
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "--exit-on-stdin-eof") {
		t.Fatalf("successful retry still passed the flag: %s", data)
	}
}

func TestLocalHelperArgvParseRunContract(t *testing.T) {
	spec := Spec{
		Settings:          settings.Default(),
		Verb:              3,
		FallbackDNS:       []string{"1.1.1.1"},
		PerAppMode:        "exclude",
		PerAppExecutables: []string{"/usr/bin/app"},
	}
	args := localHelperArgs(spec, "/tmp/c/profile.ovpn", "127.0.0.1:4000", "/tmp/c/management.pass", "/tmp/c/credentials", "/tmp/c/key.pass", true)
	if err := validateHelperArgvContract(args, true); err != nil {
		t.Fatalf("argv rejected by the expected parseRun contract: %v\nargs=%v", err, args)
	}
	argsNoFlag := localHelperArgs(spec, "/tmp/c/profile.ovpn", "127.0.0.1:4000", "/tmp/c/management.pass", "", "", false)
	if err := validateHelperArgvContract(argsNoFlag, false); err != nil {
		t.Fatalf("argv without flag rejected: %v", err)
	}
}

// validateHelperArgvContract mirrors the helper's parseRun option contract
// (internal/helper/helper.go): every argument is a known --option with a
// value, except the bare trailing --exit-on-stdin-eof flag.
func validateHelperArgvContract(args []string, expectFlag bool) error {
	if len(args) == 0 || args[0] != "run" {
		return fmt.Errorf("missing run subcommand")
	}
	withValue := map[string]bool{
		"--config": true, "--management": true, "--management-password-file": true,
		"--require-dns": true, "--kill-switch": true, "--verb": true,
		"--fallback-dns": true, "--per-app-mode": true, "--per-app-exec": true,
		"--credentials": true, "--key-password-file": true,
	}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--exit-on-stdin-eof" {
			if !expectFlag {
				return fmt.Errorf("unexpected --exit-on-stdin-eof")
			}
			if i != len(args)-1 {
				return fmt.Errorf("--exit-on-stdin-eof must be the bare last argument")
			}
			continue
		}
		if !strings.HasPrefix(arg, "--") {
			return fmt.Errorf("unexpected argument %q", arg)
		}
		if !withValue[arg] {
			return fmt.Errorf("unknown option %q", arg)
		}
		if i+1 >= len(args) {
			return fmt.Errorf("%s needs a value", arg)
		}
		i++
	}
	if expectFlag && args[len(args)-1] != "--exit-on-stdin-eof" {
		return fmt.Errorf("missing --exit-on-stdin-eof")
	}
	return nil
}

func TestSweepSkipsLiveSession(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "stop")
	spec := fakeSessionSpec(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := Start(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	waitForOVPNState(t, s, model.StateConnected)
	stale := filepath.Join(spec.DataDir, "sessions", "s-stale")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "credentials"), []byte("u\np\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SweepSessions(spec.DataDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.tempDir); err != nil {
		t.Fatalf("live session directory was removed by sweep: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale session directory survived sweep: %v", err)
	}
	s.Stop()
	drainSession(t, s, 5*time.Second)
	if _, err := os.Stat(s.tempDir); !os.IsNotExist(err) {
		t.Fatalf("session directory survived cleanup: %v", err)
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
	if sleepJumpDetected(3*time.Second, 10*time.Second, 3*time.Second) {
		t.Fatal("a small NTP step was treated as a sleep jump")
	}
	if !sleepJumpDetected(3*time.Second, 60*time.Second, 3*time.Second) {
		t.Fatal("sleep jump was not detected")
	}
}

func TestNetworkFingerprintIgnoresTunnelAndNoise(t *testing.T) {
	up := net.FlagUp | net.FlagRunning
	base := []ifaceSnapshot{
		{Name: "eth0", Flags: up, HardwareAddr: "aa", Addrs: []string{"10.0.0.2/24"}},
		{Name: "docker0", Flags: up, HardwareAddr: "bb", Addrs: []string{"172.17.0.1/16"}},
		{Name: "vEthernet (WSL)", Flags: up, HardwareAddr: "cc", Addrs: []string{"172.20.0.1/24"}},
		{Name: "awdl0", Flags: up, HardwareAddr: "dd", Addrs: []string{"192.168.9.1/24"}},
		{Name: "down0", Flags: net.FlagUp, HardwareAddr: "ee", Addrs: []string{"10.9.0.1/24"}},
	}
	baseFP := fingerprintSnapshots(base, "utun3", []string{"10.8.0.2"})
	noisy := append(append([]ifaceSnapshot(nil), base...),
		ifaceSnapshot{Name: "utun3", Flags: up, Addrs: []string{"10.8.0.2/32", "fe80::1/64"}},
		ifaceSnapshot{Name: "en0", Flags: up, Addrs: []string{"fd00::1234/64"}},
		ifaceSnapshot{Name: "wlan0", Flags: up, Addrs: []string{"fe80::abcd/64"}},
		ifaceSnapshot{Name: "llw0", Flags: up, Addrs: []string{"192.168.8.1/24"}},
	)
	if got := fingerprintSnapshots(noisy, "utun3", []string{"10.8.0.2"}); got != baseFP {
		t.Fatal("tun-only/temporary-IPv6/excluded interface changes altered the fingerprint")
	}
	// Even without a tunnel name, the interface holding the VPN IP is excluded.
	tunByIP := fingerprintSnapshots([]ifaceSnapshot{{Name: "eth9", Flags: up, Addrs: []string{"10.8.0.2/32"}}}, "", []string{"10.8.0.2"})
	empty := fingerprintSnapshots(nil, "", nil)
	if tunByIP != empty {
		t.Fatal("interface holding the VPN IP was not excluded")
	}
	changed := append([]ifaceSnapshot(nil), base...)
	changed[0] = ifaceSnapshot{Name: "eth0", Flags: up, HardwareAddr: "aa", Addrs: []string{"10.0.0.3/24"}}
	if fingerprintSnapshots(changed, "utun3", []string{"10.8.0.2"}) == baseFP {
		t.Fatal("a real address change did not alter the fingerprint")
	}
}

func TestChangeTrackerRequiresPersistence(t *testing.T) {
	tracker := &changeTracker{baseline: "a"}
	seq := []string{"b", "a", "c", "a", "b", "a", "d"}
	for i, fp := range seq {
		if tracker.feed(fp) {
			t.Fatalf("flapping change confirmed at step %d", i)
		}
	}
	if tracker.feed("x") {
		t.Fatal("first poll of a new fingerprint should only arm the candidate")
	}
	if !tracker.feed("x") {
		t.Fatal("second consecutive poll should confirm the change")
	}
	if tracker.feed("y") {
		t.Fatal("single poll after a confirmed change must not confirm")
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
		start := time.Now()
		c, err := newManagementClient(conn, "secret")
		if err != nil {
			conn.Close()
			t.Fatal(err)
		}
		// P9: a prompt without a newline must not burn the 3s read deadline.
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("management prompt without newline took %v", elapsed)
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

func newWatcherTestSession(t *testing.T) (*Session, chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	sigCh := make(chan string, 16)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		_, _ = conn.Write([]byte("ENTER PASSWORD:"))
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
				select {
				case sigCh <- strings.TrimPrefix(cmd, "signal "):
				default:
				}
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
	t.Cleanup(mgmt.Close)
	s := &Session{
		ctx:      context.Background(),
		mgmt:     mgmt,
		events:   make(chan Event, 64),
		done:     make(chan struct{}),
		stopped:  make(chan struct{}),
		exitedCh: make(chan struct{}),
	}
	s.mu.Lock()
	s.connected = true
	s.connectedAt = time.Now()
	s.mu.Unlock()
	t.Cleanup(func() { close(s.done) })
	return s, sigCh
}

func TestNetworkWatcherSignalsRestart(t *testing.T) {
	oldInterval, oldFP, oldCooldown := networkPollInterval, networkFingerprintFn, networkCooldownPeriod
	networkPollInterval = 20 * time.Millisecond
	networkCooldownPeriod = 100 * time.Millisecond
	var calls atomic.Int32
	networkFingerprintFn = func(string, []string) string {
		if calls.Add(1) <= 2 {
			return "fp-1"
		}
		return "fp-2"
	}
	t.Cleanup(func() {
		networkPollInterval, networkFingerprintFn, networkCooldownPeriod = oldInterval, oldFP, oldCooldown
	})
	s, sigCh := newWatcherTestSession(t)
	s.mu.Lock()
	s.connectedAt = time.Now().Add(-time.Minute)
	s.mu.Unlock()
	s.startNetworkWatcher()
	select {
	case sig := <-sigCh:
		if sig != "SIGUSR1" {
			t.Fatalf("management signal = %q, want SIGUSR1", sig)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("network change did not send SIGUSR1")
	}
	deadline := time.After(time.Second)
	for {
		select {
		case ev := <-s.events:
			if ev.Kind == EventState && ev.State == model.StateReconnecting {
				goto gotEvent
			}
		case <-deadline:
			t.Fatal("network change did not emit StateReconnecting")
		}
	}
gotEvent:
	if connected, _, _ := s.watcherState(); connected {
		t.Fatal("watcher did not clear the connected flag after signalling")
	}
}

func TestNetworkWatcherIgnoresFlappingAndRespectsCooldown(t *testing.T) {
	oldInterval, oldFP, oldCooldown := networkPollInterval, networkFingerprintFn, networkCooldownPeriod
	networkPollInterval = 15 * time.Millisecond
	networkCooldownPeriod = 3 * time.Second
	defer func() {
		networkPollInterval, networkFingerprintFn, networkCooldownPeriod = oldInterval, oldFP, oldCooldown
	}()
	var phase atomic.Int32
	var calls atomic.Int32
	networkFingerprintFn = func(string, []string) string {
		n := calls.Add(1)
		switch phase.Load() {
		case 0:
			if n <= 1 {
				return "base"
			}
			if n%2 == 0 {
				return fmt.Sprintf("flap-%d", n)
			}
			return "base"
		case 1:
			return "stable-1"
		default:
			return "stable-2"
		}
	}
	s, sigCh := newWatcherTestSession(t)
	s.mu.Lock()
	s.connectedAt = time.Now().Add(-time.Minute)
	s.mu.Unlock()
	s.startNetworkWatcher()
	// Let the fake flapping interface alternate for several polls.
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 8 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case sig := <-sigCh:
		t.Fatalf("flapping interface triggered %q", sig)
	default:
	}
	phase.Store(1)
	select {
	case sig := <-sigCh:
		if sig != "SIGUSR1" {
			t.Fatalf("signal = %q", sig)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("persistent change did not trigger SIGUSR1")
	}
	// Simulate a fast reconnect: connected again immediately, then another
	// persistent fingerprint change. The cooldown must prevent a loop.
	s.mu.Lock()
	s.connected = true
	s.connectedAt = time.Now()
	s.mu.Unlock()
	phase.Store(2)
	// Wait for several polls (enough for the change tracker to confirm a new
	// fingerprint several times over) while asserting no signal is sent.
	startCalls := calls.Load()
	deadline = time.Now().Add(2 * time.Second)
	for calls.Load() < startCalls+5 && time.Now().Before(deadline) {
		select {
		case sig := <-sigCh:
			t.Fatalf("cooldown did not prevent a fast reconnect loop: %q", sig)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if calls.Load() < startCalls+5 {
		t.Fatal("network watcher stopped polling during cooldown")
	}
	select {
	case sig := <-sigCh:
		t.Fatalf("cooldown did not prevent a fast reconnect loop: %q", sig)
	default:
	}
}

func TestNetworkWatcherSkippedForStaticChallenge(t *testing.T) {
	s := &Session{spec: Spec{StaticChallenge: true}, done: make(chan struct{})}
	s.startNetworkWatcher()
	// startNetworkWatcher returns without starting a goroutine; closing done
	// must not deadlock/panic.
	close(s.done)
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
		_, _ = conn.Write([]byte("ENTER PASSWORD:"))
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
