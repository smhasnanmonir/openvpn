package appui

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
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

func TestAppStartsWithoutPasswordPrompt(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open its local data: %q", a.startupError)
	}
	tt := ui.NewTester(a.View, 1000, 700)
	tt.Frame()
	if !tt.HasText("Connection") {
		t.Fatalf("main view missing; texts: %v", tt.Texts())
	}
	for _, forbidden := range []string{"Master password", "Unlock vault", "Create vault", "recovery key"} {
		if tt.HasText(forbidden) {
			t.Fatalf("unexpected vault UI %q; texts: %v", forbidden, tt.Texts())
		}
	}
}

func TestAppLaunchesAndShowsTabs(t *testing.T) {
	dir := t.TempDir()
	a := New(filepath.Join(dir, "vault.ovpnx"), dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
	tt := ui.NewTester(a.View, 1100, 780)
	if err := tt.Click("Profiles"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("No profiles yet.") {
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
	if tt.HasText("Lock vault") || tt.HasText("Vault and data") {
		t.Fatalf("vault controls should be gone; texts: %v", tt.Texts())
	}

	if err := tt.Click("Home"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Connection") {
		t.Fatalf("home not rendered; texts: %v", tt.Texts())
	}
}

func TestExistingPasswordVaultIsBackedUpAndReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	if _, err := vault.Create(path, "old-master-password"); err != nil {
		t.Fatal(err)
	}
	a := New(path, dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not create a fresh local store: %q", a.startupError)
	}
	backups, err := filepath.Glob(path + ".locked-backup-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, err = %v", backups, err)
	}
	if _, err := vault.Open(backups[0], "old-master-password"); err != nil {
		t.Fatalf("old data file was not preserved: %v", err)
	}
	// A second launch reopens the new store without prompting.
	a2 := New(path, dir, ovpn.HelperInfo{})
	if a2.svc == nil {
		t.Fatalf("second launch did not reopen: %q", a2.startupError)
	}
	a2.svc.Close()
	a.svc.Close()
}

func TestRuntimeWarningsRendered(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	a := New(path, dir, ovpn.HelperInfo{})
	if a.svc == nil {
		t.Fatalf("app did not open: %q", a.startupError)
	}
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
