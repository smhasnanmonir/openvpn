package appui

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/smhasnanmonir/openvpn/desktop/internal/ovpn"
	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
	"github.com/smhasnanmonir/openvpn/desktop/internal/vault"
)

func certBlock(payload string) string {
	return "-----BEGIN CERTIFICATE-----\n" + base64.StdEncoding.EncodeToString([]byte(payload)) +
		"\n-----END CERTIFICATE-----"
}

func writeProfile(t *testing.T, dir string) string {
	t.Helper()
	body := "client\ndev tun\nproto udp\nremote vpn.example.com 1194\nauth-user-pass\n<ca>\n" +
		certBlock("ui-test-ca") + "\n</ca>\n"
	path := filepath.Join(dir, "UI Test.ovpn")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUnlockViewRenders(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	tt := ui.NewTester(a.View, 1000, 700)
	if !tt.HasText("OpenVPN Desktop") {
		t.Fatalf("title missing; texts: %v", tt.Texts())
	}
	if !tt.HasText("Create vault") {
		t.Fatalf("create-vault button missing; texts: %v", tt.Texts())
	}
}

func TestCreateVaultThroughViewAndShowTabs(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	tt := ui.NewTester(a.View, 1100, 780)
	if err := tt.Click("Master password"); err != nil {
		t.Fatal(err)
	}
	tt.Type("test-password-123")
	if err := tt.Click("Confirm master password"); err != nil {
		t.Fatal(err)
	}
	tt.Type("test-password-123")
	if err := tt.Click("Create vault"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.recoveryKey == "" || a.pendingVault == nil {
		t.Fatalf("vault created without recovery key; error=%q texts=%v", a.unlockError, tt.Texts())
	}
	if !tt.HasText("Save your recovery key") {
		t.Fatalf("recovery key view not shown; texts: %v", tt.Texts())
	}
	if err := tt.Click("I saved it — continue"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.svc == nil {
		t.Fatalf("vault was not attached; error=%q texts=%v", a.unlockError, tt.Texts())
	}
	if !tt.HasText("Profiles") || !tt.HasText("No profiles yet.") {
		t.Fatalf("profiles tab not shown; texts: %v", tt.Texts())
	}

	path := writeProfile(t, dir)
	out := a.svc.ImportFiles([]string{path})
	if len(out) != 1 || !out[0].OK() {
		t.Fatalf("import = %+v", out)
	}
	tt.Frame()
	if !tt.HasText("UI Test") {
		t.Fatalf("profile not rendered; texts: %v", tt.Texts())
	}

	if err := tt.Click("Settings"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Require tunnel DNS") {
		t.Fatalf("settings not rendered; texts: %v", tt.Texts())
	}
	if runtime.GOOS == "linux" && !tt.HasText("Kill switch (nftables)") {
		t.Fatalf("kill-switch setting missing; texts: %v", tt.Texts())
	}

	if err := tt.Click("Home"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Connection") {
		t.Fatalf("home not rendered; texts: %v", tt.Texts())
	}
}

func TestUnlockWrongPassword(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	if _, err := vault.Create(path, "the-right-password"); err != nil {
		t.Fatal(err)
	}
	a := New(path, dir, ovpn.HelperInfo{})
	a.password = "the-wrong-password"
	a.submitUnlock()
	if a.svc != nil {
		t.Fatal("a wrong password unlocked the vault")
	}
	if !strings.Contains(a.unlockError, "wrong master password") {
		t.Fatalf("unlock error = %q", a.unlockError)
	}
}

func TestRecoveryKeyUnlocksAndResetsPassword(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, key, err := vault.CreateWithRecovery(path, "old-password-123")
	if err != nil {
		t.Fatal(err)
	}
	if err := v.UpdateSettings(func(s *settings.Settings) error {
		s.RequireTunnelDNS = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	v.Lock()

	a := New(path, dir, ovpn.HelperInfo{})
	tt := ui.NewTester(a.View, 1100, 780)
	tt.Frame()
	if err := tt.Click("Use recovery key instead"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Recovery key"); err != nil {
		t.Fatal(err)
	}
	tt.Type(key)
	tt.Frame()
	if err := tt.Click("Unlock with key"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Set a new master password") {
		t.Fatalf("new-password step missing; texts: %v", tt.Texts())
	}
	if err := tt.Click("New master password"); err != nil {
		t.Fatal(err)
	}
	tt.Type("new-password-456")
	if err := tt.Click("Confirm new master password"); err != nil {
		t.Fatal(err)
	}
	tt.Type("new-password-456")
	tt.Frame()
	if err := tt.Click("Set password and unlock"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.svc == nil {
		t.Fatalf("recovered vault did not attach; error=%q texts=%v", a.unlockError, tt.Texts())
	}
	if !a.svc.Settings().RequireTunnelDNS {
		t.Fatal("vault contents were not preserved through recovery")
	}
	if _, err := vault.Open(path, "old-password-123"); !errors.Is(err, vault.ErrWrongPassword) {
		t.Fatalf("old password still works: %v", err)
	}
	if _, err := vault.Open(path, "new-password-456"); err != nil {
		t.Fatalf("new password does not work: %v", err)
	}
	if _, err := vault.OpenWithRecovery(path, key); err != nil {
		t.Fatalf("recovery key no longer works: %v", err)
	}
}

func TestResetVaultBacksUpLockedVault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	if _, err := vault.Create(path, "old-password-123"); err != nil {
		t.Fatal(err)
	}
	a := New(path, dir, ovpn.HelperInfo{})
	tt := ui.NewTester(a.View, 1100, 780)
	tt.Frame()
	if err := tt.Click("Reset vault"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Back up and reset") {
		t.Fatalf("reset confirmation not shown; texts: %v", tt.Texts())
	}
	if err := tt.Click("Back up and reset"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.svc != nil || !a.creating {
		t.Fatalf("vault was not reset; error=%q texts=%v", a.unlockError, tt.Texts())
	}
	if vault.Exists(path) {
		t.Fatal("old vault still exists at the active path")
	}
	backups, err := filepath.Glob(path + ".locked-backup-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, err = %v", backups, err)
	}
	if _, err := vault.Open(backups[0], "old-password-123"); err != nil {
		t.Fatalf("backup is not the original vault: %v", err)
	}
	if !tt.HasText("Create your vault") {
		t.Fatalf("create-vault view not shown; texts: %v", tt.Texts())
	}
}

func TestRuntimeWarningsRendered(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, err := vault.Create(path, "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	a := New(path, dir, ovpn.HelperInfo{})
	a.attach(v)
	out := a.svc.ImportFiles([]string{writeProfile(t, dir)})
	if len(out) != 1 || !out[0].OK() {
		t.Fatalf("import = %+v", out)
	}
	if err := a.svc.UpdateSettings(func(s *settings.Settings) error {
		s.SplitTunnel = settings.SplitExclude
		s.SplitTunnelCIDRs = "10.0.0.0/8"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tt := ui.NewTester(a.View, 1100, 780)
	if !tt.HasText("Security notices") {
		t.Fatalf("warnings card missing; texts: %v", tt.Texts())
	}
	if !tt.HasText("The listed networks bypass the VPN. Their traffic is not protected and can expose your IP address.") {
		t.Fatalf("split-tunnel warning missing; texts: %v", tt.Texts())
	}
}
