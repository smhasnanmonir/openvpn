//go:build !testenv

package appui

import (
	"path/filepath"
	"testing"

	"github.com/smhasnanmonir/openvpn/desktop/internal/ovpn"
	"github.com/smhasnanmonir/openvpn/desktop/internal/vault"
)

func TestPassphraseEnvIgnoredInReleaseBuilds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	if _, err := vault.Create(path, "the-right-password"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENVPN_DESKTOP_PASSPHRASE", "the-right-password")
	a := New(path, dir, ovpn.HelperInfo{})
	if a.svc != nil {
		t.Fatal("OPENVPN_DESKTOP_PASSPHRASE unlocked the vault in a release build")
	}
}
