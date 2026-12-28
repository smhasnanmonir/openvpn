package appui

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/ovpn"
	"github.com/smhasnanmonir/openvpn/desktop/internal/vault"
)

func TestRememberOptionIsOffByDefault(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	if a.remember {
		t.Fatal("remember on this device must be opt-in (off by default)")
	}
}

func TestLockClearsCredentialFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, err := vault.Create(path, "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	a := New(path, dir, ovpn.HelperInfo{})
	a.attach(v)
	t.Cleanup(a.svc.Close)
	a.credUsername = "user"
	a.credPassword = "secret"
	a.credKeyPass = "key-secret"
	a.credResponse = "otp"
	a.lock()
	if a.credUsername != "" || a.credPassword != "" || a.credKeyPass != "" || a.credResponse != "" {
		t.Fatalf("lock left credential fields: %q %q %q %q",
			a.credUsername, a.credPassword, a.credKeyPass, a.credResponse)
	}
}

func TestInstallHelperRunsOffTheUIThread(t *testing.T) {
	orig := installHelper
	t.Cleanup(func() { installHelper = orig })
	started := make(chan struct{})
	release := make(chan struct{})
	installHelper = func(ovpn.HelperInfo) error {
		close(started)
		<-release
		return errors.New("administrator approval was cancelled")
	}
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	done := make(chan func(), 1)
	a.runOnUI = func(fn func()) { done <- fn }

	a.InstallHelper()
	if !a.helperInstalling {
		t.Fatal("install state was not set before returning")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("helper install did not start")
	}
	close(release)
	var finish func()
	select {
	case finish = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("install result was not dispatched to the UI")
	}
	finish()
	if a.helperInstalling {
		t.Fatal("install state was not cleared")
	}
	if !strings.Contains(a.helperError, "cancelled") {
		t.Fatalf("helperError = %q", a.helperError)
	}
}

func TestConnectWithMissingHelperStartsInstallAndKeepsPendingConnect(t *testing.T) {
	orig := installHelper
	t.Cleanup(func() { installHelper = orig })
	installHelper = func(ovpn.HelperInfo) error {
		time.Sleep(10 * time.Millisecond)
		return errors.New("cancelled")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, err := vault.Create(path, "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	a := New(path, dir, ovpn.HelperInfo{InstallAvailable: true, Detail: "missing"})
	a.attach(v)
	t.Cleanup(a.svc.Close)
	done := make(chan func(), 1)
	a.runOnUI = func(fn func()) { done <- fn }
	a.connect()
	if !a.helperInstalling || !a.pendingConnectAfterInstall {
		t.Fatalf("async install not started: installing=%v pending=%v", a.helperInstalling, a.pendingConnectAfterInstall)
	}
	select {
	case finish := <-done:
		finish()
	case <-time.After(2 * time.Second):
		t.Fatal("install result was not dispatched")
	}
	if a.pendingConnectAfterInstall {
		t.Fatal("pending connect was not cleared after the install failed")
	}
}

func TestOpenImportDialogUsesCapturedService(t *testing.T) {
	origOpen := openImportFiles
	t.Cleanup(func() { openImportFiles = origOpen })
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, err := vault.Create(path, "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	a := New(path, dir, ovpn.HelperInfo{})
	a.attach(v)
	started := make(chan struct{})
	release := make(chan struct{})
	openImportFiles = func(*mygo.Window) ([]string, error) {
		close(started)
		<-release
		return []string{writeProfile(t, dir)}, nil
	}
	applied := make(chan func(), 1)
	a.runOnUI = func(fn func()) { applied <- fn }

	a.openImportDialog()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("file dialog was not opened")
	}
	a.lock() // clears a.svc while the dialog goroutine is still running
	close(release)
	var apply func()
	select {
	case apply = <-applied:
	case <-time.After(2 * time.Second):
		t.Fatal("import result was not dispatched")
	}
	apply() // must not dereference the now-nil a.svc
}

func TestTrayPresentationFollowsSnapshot(t *testing.T) {
	if tip, connect, disconnect := trayPresentation(true, model.Snapshot{}); tip != "OpenVPN Desktop — locked" || connect || disconnect {
		t.Fatalf("locked tray = %q connect=%v disconnect=%v", tip, connect, disconnect)
	}
	snap := model.Snapshot{State: model.StateConnected, ProfileName: "Work"}
	if tip, connect, disconnect := trayPresentation(false, snap); !strings.Contains(tip, "Protected") || !strings.Contains(tip, "Work") || connect || !disconnect {
		t.Fatalf("connected tray = %q connect=%v disconnect=%v", tip, connect, disconnect)
	}
	snap = model.Snapshot{State: model.StateDisconnected, ProfileName: "Work"}
	if tip, connect, disconnect := trayPresentation(false, snap); !strings.Contains(tip, "Disconnected") || !connect || disconnect {
		t.Fatalf("disconnected tray = %q connect=%v disconnect=%v", tip, connect, disconnect)
	}
	snap = model.Snapshot{State: model.StateConnecting}
	if tip, connect, disconnect := trayPresentation(false, snap); !strings.Contains(tip, "Connecting") || connect || !disconnect {
		t.Fatalf("connecting tray = %q connect=%v disconnect=%v", tip, connect, disconnect)
	}
	snap = model.Snapshot{State: model.StateConnected, PausedForPortal: true}
	if tip, _, _ := trayPresentation(false, snap); !strings.Contains(tip, "Paused for sign-in") {
		t.Fatalf("paused tray = %q", tip)
	}
}

func TestQuitConfirmationOnlyWhenSessionActive(t *testing.T) {
	for _, tc := range []struct {
		state model.VPNState
		want  bool
	}{
		{model.StateDisconnected, false},
		{model.StatePreparing, true},
		{model.StateConnecting, true},
		{model.StateConnected, true},
		{model.StateReconnecting, true},
		{model.StateDisconnecting, false},
		{model.StateAuthFailed, false},
		{model.StateError, false},
	} {
		if got := shouldConfirmQuit(model.Snapshot{State: tc.state}); got != tc.want {
			t.Errorf("shouldConfirmQuit(%s) = %v, want %v", tc.state, got, tc.want)
		}
	}
}

func TestLockedWindowCloseFollowsPlatformTrayDefault(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	a.SetTrayAvailable(true)
	if got, want := a.ShouldHideOnClose(), minimizeToTrayByDefault(); got != want {
		t.Fatalf("locked ShouldHideOnClose() = %v, want %v", got, want)
	}
	a.SetTrayAvailable(false)
	if a.ShouldHideOnClose() {
		t.Fatal("without a tray, closing must quit so the user is not stranded")
	}
}
