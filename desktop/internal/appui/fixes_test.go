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
)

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
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
	t.Cleanup(a.svc.Close)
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
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{InstallAvailable: true, Detail: "missing"})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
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

func TestPendingConnectSetWhileInstallAlreadyRunning(t *testing.T) {
	orig := installHelper
	t.Cleanup(func() { installHelper = orig })
	started := make(chan struct{})
	release := make(chan struct{})
	installHelper = func(ovpn.HelperInfo) error {
		close(started)
		<-release
		return errors.New("cancelled")
	}
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
	t.Cleanup(a.svc.Close)
	done := make(chan func(), 1)
	a.runOnUI = func(fn func()) { done <- fn }

	a.startInstallHelper(false)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("helper install did not start")
	}
	a.startInstallHelper(true)
	if !a.pendingConnectAfterInstall {
		t.Fatal("connect request during an install did not set the pending flag")
	}
	close(release)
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
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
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
	a.Shutdown() // clears a.svc while the dialog goroutine is still running
	close(release)
	var apply func()
	select {
	case apply = <-applied:
	case <-time.After(2 * time.Second):
		t.Fatal("import result was not dispatched")
	}
	apply() // must not dereference the now-nil a.svc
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

func TestOnBeforeQuitConfirmsWhileActive(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
	t.Cleanup(a.svc.Close)
	snap := model.Snapshot{State: model.StateConnected}
	a.testSnapshot = &snap
	e := &mygo.QuitEvent{}
	a.OnBeforeQuit(e)
	if !e.DefaultPrevented() {
		t.Fatal("quitting while connected did not prevent the quit")
	}
	if !a.quitConfirm {
		t.Fatal("quitting while connected did not open the confirmation")
	}
	if a.forceQuit.Load() {
		t.Fatal("a prevented quit must not be marked forced")
	}
}

func TestOnBeforeQuitWhenIdleAllowsQuit(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
	t.Cleanup(a.svc.Close)
	e := &mygo.QuitEvent{}
	a.OnBeforeQuit(e)
	if e.DefaultPrevented() {
		t.Fatal("an idle quit must not be prevented")
	}
	if a.quitConfirm {
		t.Fatal("an idle quit must not show the confirmation")
	}
	if !a.forceQuit.Load() {
		t.Fatal("an approved quit should mark the close handlers as allowed")
	}
}
