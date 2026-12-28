package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/fakeovpn"
	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/ovpn"
	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
	"github.com/smhasnanmonir/openvpn/desktop/internal/vault"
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

func newFakeService(t *testing.T, profileExtra string) (*Service, string, model.Credentials) {
	t.Helper()
	t.Setenv("OVPN_TEST_FAKE_HELPER", "1")
	dir := t.TempDir()
	v, err := vault.Create(filepath.Join(dir, "vault.ovpnx"), "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	svc := New(v, dir, ovpn.HelperInfo{
		Path:      os.Args[0],
		Mode:      ovpn.PrivilegeDirect,
		Available: true,
		Detail:    "fake helper",
	}, nil)
	t.Cleanup(svc.Close)
	path := writeFile(t, dir, "fake.ovpn", profileBody(true, profileExtra))
	out := svc.ImportFiles([]string{path})
	if len(out) != 1 || !out[0].OK() {
		t.Fatalf("import failed: %+v", out)
	}
	creds := model.Credentials{Username: "u", Password: "p"}
	if strings.Contains(profileExtra, "static-challenge") {
		creds.Response = "654321"
	}
	return svc, out[0].ProfileID, creds
}

func waitFakeState(t *testing.T, svc *Service, want model.VPNState, timeout time.Duration) model.Snapshot {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last model.Snapshot
	for time.Now().Before(deadline) {
		last = svc.Snapshot()
		if last.State == want {
			return last
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; last=%+v\nlogs:\n%s", want, last, fakeLogs(svc))
	return last
}

func waitFakeTerminal(t *testing.T, svc *Service, timeout time.Duration) model.Snapshot {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last model.Snapshot
	for time.Now().Before(deadline) {
		last = svc.Snapshot()
		if last.State == model.StateError || last.State == model.StateAuthFailed {
			return last
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for an error state; last=%+v\nlogs:\n%s", last, fakeLogs(svc))
	return last
}

func fakeLogs(svc *Service) string {
	var b strings.Builder
	for _, e := range svc.Logs() {
		b.WriteString("[" + string(e.Level) + "] " + e.Message + "\n")
	}
	return b.String()
}

func shortRetryPolicy(max int) func() {
	old := retryPolicy
	retryPolicy = func() ovpn.RetryPolicy {
		return ovpn.RetryPolicy{Initial: 20 * time.Millisecond, MaxDelay: 40 * time.Millisecond, MaxAttempts: max}
	}
	return func() { retryPolicy = old }
}

func enableOverlapCheck(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "overlap.marker")
	t.Setenv("FAKE_HELPER_LOCKFILE", filepath.Join(dir, "fake.lock"))
	t.Setenv("FAKE_HELPER_OVERLAP_MARKER", marker)
	return marker
}

func assertNoOverlap(t *testing.T, marker string) {
	t.Helper()
	if data, err := os.ReadFile(marker); err == nil {
		t.Fatalf("two fake OpenVPN sessions overlapped: %s", data)
	}
}

func TestConnectDisconnectConnectRace(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "stop")
	marker := enableOverlapCheck(t)
	svc, id, creds := newFakeService(t, "")
	if err := svc.SetCredentials(id, creds); err != nil {
		t.Fatal(err)
	}
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	waitFakeState(t, svc, model.StateConnected, 5*time.Second)
	for i := 0; i < 3; i++ {
		svc.Disconnect()
		if err := svc.Connect(id, creds); err != nil {
			t.Fatalf("Connect right after Disconnect: %v", err)
		}
		waitFakeState(t, svc, model.StateConnected, 5*time.Second)
	}
	svc.Disconnect()
	waitFakeState(t, svc, model.StateDisconnected, 5*time.Second)
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	waitFakeState(t, svc, model.StateConnected, 5*time.Second)
	if err := svc.Reconnect(); err != nil {
		t.Fatalf("Reconnect: %v", err)
	}
	waitFakeState(t, svc, model.StateConnected, 5*time.Second)
	svc.Disconnect()
	waitFakeState(t, svc, model.StateDisconnected, 5*time.Second)
	assertNoOverlap(t, marker)
}

func TestDisconnectDuringLaunch(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "stop")
	marker := enableOverlapCheck(t)
	svc, id, creds := newFakeService(t, "")
	for i := 0; i < 3; i++ {
		if err := svc.Connect(id, creds); err != nil {
			t.Fatal(err)
		}
		svc.Disconnect()
		// Immediately start another Connect while the first launch/session may
		// still be shutting down (P3/P14).
		if err := svc.Connect(id, creds); err != nil {
			t.Fatalf("Connect right after disconnect during launch: %v", err)
		}
		waitFakeState(t, svc, model.StateConnected, 5*time.Second)
		svc.Disconnect()
		waitFakeState(t, svc, model.StateDisconnected, 5*time.Second)
	}
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	waitFakeState(t, svc, model.StateConnected, 5*time.Second)
	svc.Disconnect()
	waitFakeState(t, svc, model.StateDisconnected, 5*time.Second)
	assertNoOverlap(t, marker)
}

func TestFatalLogClassification(t *testing.T) {
	cases := []struct {
		line  string
		fatal bool
	}{
		{"TLS Error: TLS key negotiation failed to occur within 60 seconds (check your network connectivity)", false},
		{"TLS Error: TLS handshake failed", false},
		{"VERIFY ERROR: depth=0, CN=bad", true},
		{"VERIFY X509NAME ERROR: bad, must be good", true},
		{"VERIFY KU ERROR", true},
		{"VERIFY EKU ERROR", true},
		{"TLS Error: certificate verify failed", true},
		{"TLS Error: --tls-verify/--peer-fingerprint certificate hash verification failed", true},
		{"VERIFY CRL: certificate 1234 is revoked", true},
		{"AUTH_FAILED", true},
		{"Options error: --up script failed", false},
	}
	for _, c := range cases {
		if _, got := fatalLogReason(c.line); got != c.fatal {
			t.Fatalf("fatalLogReason(%q) = %v, want %v", c.line, got, c.fatal)
		}
	}
}

func TestTLSKeyNegotiationFailureIsRetryable(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "exit")
	t.Setenv("FAKE_HELPER_LOG", "TLS Error: TLS key negotiation failed to occur within 60 seconds (check your network connectivity)")
	defer shortRetryPolicy(1)()
	svc, id, creds := newFakeService(t, "")
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	snap := waitFakeTerminal(t, svc, 5*time.Second)
	if strings.Contains(strings.ToLower(snap.Error), "certificate") {
		t.Fatalf("a TLS negotiation timeout was classified as a certificate failure: %q", snap.Error)
	}
	if !strings.Contains(snap.Error, "could not be restored") {
		t.Fatalf("expected a retry-budget error, got %q", snap.Error)
	}
}

func TestFatalFlagsResetOnConnected(t *testing.T) {
	// P7: a fatal VERIFY ERROR stops the session immediately. A CONNECTED
	// event racing behind it must not reset/clear the fatal flag or trigger a
	// retry; the session ends as a deterministic certificate error.
	t.Setenv("FAKE_HELPER_MODE", "connected-exit")
	t.Setenv("FAKE_HELPER_MGMT_LOG", "VERIFY ERROR: depth=0, CN=bad")
	record := filepath.Join(t.TempDir(), "launches.txt")
	t.Setenv("FAKE_HELPER_RECORD", record)
	defer shortRetryPolicy(3)()
	svc, id, creds := newFakeService(t, "")
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	snap := waitFakeTerminal(t, svc, 5*time.Second)
	if snap.State != model.StateError || !strings.Contains(strings.ToLower(snap.Error), "certificate") {
		t.Fatalf("expected a fatal certificate error, got state=%s error=%q", snap.State, snap.Error)
	}
	if strings.Contains(snap.Error, "could not be restored") {
		t.Fatalf("fatal certificate error was retried: %q", snap.Error)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(data)), "\n"); len(lines) != 1 {
		t.Fatalf("expected exactly one launch, got %d:\n%s", len(lines), data)
	}
}

func TestCertificateVerifyFailureIsFatal(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "exit")
	t.Setenv("FAKE_HELPER_MGMT_LOG", "VERIFY ERROR: depth=0, CN=bad")
	defer shortRetryPolicy(3)()
	svc, id, creds := newFakeService(t, "")
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	snap := waitFakeTerminal(t, svc, 5*time.Second)
	if snap.State != model.StateError || !strings.Contains(snap.Error, "certificate could not be verified") {
		t.Fatalf("expected a fatal certificate error, got state=%s error=%q", snap.State, snap.Error)
	}
}

func TestStaticChallengeResponseNotReplayed(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "connected-exit")
	t.Setenv("FAKE_HELPER_EXIT_DELAY_MS", "800")
	record := filepath.Join(t.TempDir(), "launches.txt")
	t.Setenv("FAKE_HELPER_RECORD", record)
	defer shortRetryPolicy(3)()
	svc, id, creds := newFakeService(t, "static-challenge \"Enter code\" 1\n")
	if creds.Response == "" {
		t.Fatal("test setup: missing static challenge response")
	}
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	snap := waitFakeState(t, svc, model.StateAuthFailed, 6*time.Second)
	if !strings.Contains(snap.Error, "static-challenge response was already used") {
		t.Fatalf("unexpected error: %q", snap.Error)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected exactly one launch, got %d:\n%s", len(lines), data)
	}
	if strings.Contains(lines[0], "--credentials") || strings.Contains(lines[0], "SCRV1") {
		t.Fatalf("static-challenge profile must not pass an auth file/SCRV1: %s", lines[0])
	}
}

func TestSettingsSnapshotOncePerConnect(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "connected-exit")
	t.Setenv("FAKE_HELPER_EXIT_DELAY_MS", "600")
	record := filepath.Join(t.TempDir(), "launches.txt")
	t.Setenv("FAKE_HELPER_RECORD", record)
	defer shortRetryPolicy(3)()
	svc, id, creds := newFakeService(t, "")
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	waitFakeState(t, svc, model.StateConnected, 5*time.Second)
	if err := svc.UpdateSettings(func(s *settings.Settings) error {
		s.RequireTunnelDNS = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ := os.ReadFile(record)
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) >= 2 {
			for _, line := range lines[:2] {
				if !strings.Contains(line, "--require-dns 1") {
					t.Fatalf("retry used a newer settings snapshot: %s", line)
				}
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("second launch did not happen; record=%q", string(data))
		}
		time.Sleep(20 * time.Millisecond)
	}
	svc.Disconnect()
}

func TestPortalPauseResumeImmediately(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	t.Setenv("FAKE_HELPER_MODE", "stop")
	svc, id, creds := newFakeService(t, "")
	if err := svc.SetCredentials(id, creds); err != nil {
		t.Fatal(err)
	}
	if err := svc.UpdateSettings(func(s *settings.Settings) error {
		s.PortalProbeURL = srv.URL
		s.AutoPortalDetect = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	waitFakeState(t, svc, model.StateConnected, 5*time.Second)
	if err := svc.PauseForPortal(); err != nil {
		t.Fatal(err)
	}
	if err := svc.ResumeFromPortal(); err != nil {
		t.Fatal(err)
	}
	waitFakeState(t, svc, model.StateConnected, 5*time.Second)
	for _, e := range svc.Logs() {
		if strings.Contains(e.Message, "already active") {
			t.Fatalf("pause/resume raced: %s", e.Message)
		}
	}
	svc.Disconnect()
	waitFakeState(t, svc, model.StateDisconnected, 5*time.Second)
}

func TestCloseWaitsForLoopThenLocksVault(t *testing.T) {
	t.Setenv("FAKE_HELPER_MODE", "stop")
	svc, id, creds := newFakeService(t, "")
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	waitFakeState(t, svc, model.StateConnected, 5*time.Second)
	done := make(chan struct{})
	go func() {
		svc.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	if _, err := svc.Vault().Profiles(); !errors.Is(err, vault.ErrLocked) {
		t.Fatalf("vault was not locked by Close: %v", err)
	}
}

func TestKillSwitchRecoveryBlocksConnect(t *testing.T) {
	oldSupported, oldCleanup := killSwitchSupported, cleanupKillSwitchFn
	killSwitchSupported = func() bool { return true }
	t.Cleanup(func() {
		killSwitchSupported = oldSupported
		cleanupKillSwitchFn = oldCleanup
	})
	t.Setenv("OVPN_TEST_FAKE_HELPER", "1")
	dir := t.TempDir()
	v, err := vault.Create(filepath.Join(dir, "vault.ovpnx"), "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	if err := v.UpdateSettings(func(st *settings.Settings) error {
		st.KillSwitch = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	recovered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	cleanupKillSwitchFn = func(ctx context.Context, h ovpn.HelperInfo) error {
		first := false
		once.Do(func() { first = true; close(recovered) })
		if first {
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	svc := New(v, dir, ovpn.HelperInfo{
		Path:      os.Args[0],
		Mode:      ovpn.PrivilegeDirect,
		Available: true,
		Detail:    "fake helper",
	}, nil)
	t.Cleanup(svc.Close)
	recoveryDone := svc.loopDone
	if recoveryDone == nil {
		t.Fatal("New did not expose startup recovery through loopDone")
	}
	select {
	case <-recovered:
	case <-time.After(2 * time.Second):
		t.Fatal("startup recovery did not run")
	}
	select {
	case <-recoveryDone:
		t.Fatal("recovery finished before the cleanup returned")
	default:
	}
	path := writeFile(t, dir, "fake.ovpn", profileBody(true, ""))
	out := svc.ImportFiles([]string{path})
	if len(out) != 1 || !out[0].OK() {
		t.Fatalf("import failed: %+v", out)
	}
	creds := model.Credentials{Username: "u", Password: "p"}
	if err := svc.Connect(out[0].ProfileID, creds); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if snap := svc.Snapshot(); snap.State != model.StatePreparing {
		t.Fatalf("Connect did not wait for startup recovery: state=%s", snap.State)
	}
	close(release)
	select {
	case <-recoveryDone:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery done channel was not closed")
	}
	waitFakeState(t, svc, model.StateConnected, 5*time.Second)
}

func TestKillSwitchCleanupFailureSetsVisibleError(t *testing.T) {
	oldSupported, oldCleanup := killSwitchSupported, cleanupKillSwitchFn
	killSwitchSupported = func() bool { return true }
	t.Cleanup(func() {
		killSwitchSupported = oldSupported
		cleanupKillSwitchFn = oldCleanup
	})
	cleanupKillSwitchFn = func(context.Context, ovpn.HelperInfo) error { return nil }
	t.Setenv("FAKE_HELPER_MODE", "stop")
	svc, id, creds := newFakeService(t, "")
	if err := svc.UpdateSettings(func(st *settings.Settings) error {
		st.KillSwitch = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Connect(id, creds); err != nil {
		t.Fatal(err)
	}
	waitFakeState(t, svc, model.StateConnected, 6*time.Second)
	cleanupKillSwitchFn = func(context.Context, ovpn.HelperInfo) error {
		return errors.New("pkexec prompt dismissed")
	}
	svc.Disconnect()
	deadline := time.Now().Add(6 * time.Second)
	for {
		snap := svc.Snapshot()
		if strings.Contains(snap.Error, "Kill switch is still active; networking is blocked. Run ") &&
			strings.Contains(snap.Error, os.Args[0]) && strings.Contains(snap.Error, "run --cleanup or reconnect") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("cleanup failure was not visible in the snapshot: state=%s error=%q", snap.State, snap.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
