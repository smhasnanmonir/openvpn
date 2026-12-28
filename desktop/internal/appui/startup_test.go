package appui

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/smhasnanmonir/openvpn/desktop/internal/autostart"
	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/ovpn"
)

func TestShouldHideOnCloseRequiresTray(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
	t.Cleanup(a.svc.Close)

	if a.ShouldHideOnClose() {
		t.Fatal("no tray must close")
	}
	a.SetTrayAvailable(true)
	if !a.ShouldHideOnClose() {
		t.Fatal("a tray must keep the app running on close or minimize")
	}
	a.ForceQuit()
	if a.ShouldHideOnClose() {
		t.Fatal("a real quit must not be prevented")
	}
}

func TestTrayStatusReflectsSettingsAndProfiles(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
	t.Cleanup(a.svc.Close)

	st := a.TrayStatus()
	if st.State != model.StateDisconnected || st.ProfileName != "" {
		t.Fatalf("fresh tray status = %+v", st)
	}
	out := a.svc.ImportFiles([]string{writeProfile(t, dir)})
	if len(out) != 1 || !out[0].OK() {
		t.Fatalf("import = %+v", out)
	}
	st = a.TrayStatus()
	if st.ProfileName != "UI Test" {
		t.Fatalf("tray profile = %+v", st)
	}
	a.Shutdown()
	if st := a.TrayStatus(); st.State != model.StateDisconnected || st.ProfileName != "" {
		t.Fatalf("shutdown tray status = %+v", st)
	}
}

func TestInstallAutostartFromUI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	switch runtime.GOOS {
	case "windows":
		restore := autostart.SetRunValueNameForTest(fmt.Sprintf("OpenVPN Desktop Test %d", os.Getpid()))
		t.Cleanup(func() {
			_ = autostart.Remove()
			restore()
		})
	case "darwin":
		restore := autostart.SetLaunchAgentForTest("com.example.openvpn-desktop.test",
			filepath.Join(dir, "test.plist"))
		t.Cleanup(restore)
	}
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
	t.Cleanup(a.svc.Close)

	a.installAutostart()
	if a.autostartError != "" {
		t.Fatal(a.autostartError)
	}
	if !a.autostartInstalled || !autostart.Installed() {
		t.Fatal("autostart entry was not installed")
	}
	a.removeAutostart()
	if a.autostartError != "" || a.autostartInstalled || autostart.Installed() {
		t.Fatalf("autostart entry was not removed: error=%q installed=%v", a.autostartError, a.autostartInstalled)
	}
}

func TestPendingAutoConnectStartsSession(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	a := New(path, dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
	t.Cleanup(a.svc.Close)
	out := a.svc.ImportFiles([]string{writeProfile(t, dir)})
	if len(out) != 1 || !out[0].OK() {
		t.Fatalf("import = %+v", out)
	}
	if err := a.svc.SetCredentials(out[0].ProfileID, model.Credentials{Username: "u", Password: "p"}); err != nil {
		t.Fatal(err)
	}
	a.pendingAutoConnect = true
	_ = ui.NewTester(a.View, 1100, 780)
	snap := a.svc.Snapshot()
	if snap.ProfileID != out[0].ProfileID {
		t.Fatalf("auto-connect did not select the profile: %+v", snap)
	}
	if snap.State == model.StateDisconnected {
		t.Fatalf("auto-connect did not start a session: %+v", snap)
	}
}
