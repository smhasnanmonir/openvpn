package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
)

func testProfile(id string) model.StoredProfile {
	return model.StoredProfile{
		Summary: model.ProfileSummary{
			ID:        id,
			Name:      "Test VPN",
			Emoji:     "🔒",
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		},
		Config: "client\ndev tun\nremote vpn.example.com 1194\n<ca>\nX\n</ca>\n",
	}
}

func TestVaultRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, err := Create(path, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("vault mode = %o, want 600", st.Mode().Perm())
	}
	if err := v.AddProfile(testProfile("p1")); err != nil {
		t.Fatal(err)
	}
	if err := v.SetCredentials("p1", model.Credentials{Username: "alice", Password: "s3cret"}); err != nil {
		t.Fatal(err)
	}
	if err := v.UpdateSettings(func(s *settings.Settings) error {
		s.RequireTunnelDNS = true
		s.FallbackDNS = "1.1.1.1, 9.9.9.9"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	opened, err := Open(path, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := opened.Profiles()
	if err != nil || len(profiles) != 1 || profiles[0].ID != "p1" {
		t.Fatalf("profiles = %+v, err = %v", profiles, err)
	}
	creds := opened.Credentials("p1")
	if creds.Username != "alice" || creds.Password != "s3cret" {
		t.Fatalf("credentials = %+v", creds)
	}
	if got := opened.Settings().FallbackDNS; got != "1.1.1.1, 9.9.9.9" {
		t.Fatalf("fallback DNS = %q", got)
	}
	if opened.Selected() != "p1" {
		t.Fatalf("selected = %q", opened.Selected())
	}
}

func TestVaultWrongPasswordAndLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	if _, err := Create(path, "a-good-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, "the-wrong-password"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("expected ErrWrongPassword, got %v", err)
	}
	if _, err := Open(filepath.Join(dir, "missing"), "x"); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("expected ErrNotInitialized, got %v", err)
	}
	if _, err := Create(path, "another-good-password"); !errors.Is(err, ErrExists) {
		t.Fatalf("expected ErrExists, got %v", err)
	}
}

func TestVaultChangePassword(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, err := Create(path, "first-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := v.ChangePassword("first-password", "second-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, "first-password"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("old password still works: %v", err)
	}
	if _, err := Open(path, "second-password"); err != nil {
		t.Fatalf("new password does not work: %v", err)
	}
}

func TestVaultLockAndDelete(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, err := Create(path, "a-good-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := v.AddProfile(testProfile("p1")); err != nil {
		t.Fatal(err)
	}
	if err := v.SetCredentials("p1", model.Credentials{Username: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := v.DeleteProfile("p1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := v.Profile("p1"); ok {
		t.Fatal("profile still exists")
	}
	if !v.Credentials("p1").IsEmpty() {
		t.Fatal("credentials were not deleted with the profile")
	}
	v.Lock()
	if _, err := v.Profiles(); !errors.Is(err, ErrLocked) {
		t.Fatalf("expected ErrLocked, got %v", err)
	}
}

func TestVaultRejectsShortPassword(t *testing.T) {
	dir := t.TempDir()
	if _, err := Create(filepath.Join(dir, "vault.ovpnx"), "short"); err == nil {
		t.Fatal("expected a short-password error")
	}
}

func TestOpenOrCreateReusesLocalStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, err := OpenOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.AddProfile(testProfile("p1")); err != nil {
		t.Fatal(err)
	}
	v.Lock()

	reopened, err := OpenOrCreate(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	profiles, err := reopened.Profiles()
	if err != nil || len(profiles) != 1 || profiles[0].ID != "p1" {
		t.Fatalf("profiles = %+v, err = %v", profiles, err)
	}
}

func TestOpenOrCreateBacksUpPasswordVault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	if _, err := Create(path, "old-master-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenOrCreate(path); err != nil {
		t.Fatalf("OpenOrCreate: %v", err)
	}
	backups, err := filepath.Glob(path + ".locked-backup-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, err = %v", backups, err)
	}
	if _, err := Open(backups[0], "old-master-password"); err != nil {
		t.Fatalf("backup did not preserve the old vault: %v", err)
	}
	// The fresh store opens automatically on the next launch.
	if _, err := OpenOrCreate(path); err != nil {
		t.Fatalf("reopen fresh store: %v", err)
	}
}

func TestVaultOpenDefaultsMissingBoolSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	const password = "a-good-password"
	salt := make([]byte, saltLen)
	key := deriveKey(password, salt)
	plain := []byte(`{"version":1,"profiles":{},"credentials":{},"settings":{"fallbackDns":"1.1.1.1"}}`)
	// Encrypt the legacy settings JSON directly with the vault format.
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	ciphertext := gcm.Seal(nil, nonce, plain, aad())
	var buf bytes.Buffer
	buf.WriteString(magic)
	buf.WriteByte(formatByte)
	buf.Write(salt)
	buf.Write(nonce)
	buf.Write(ciphertext)
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(path, password)
	if err != nil {
		t.Fatal(err)
	}
	if !opened.Settings().RequireTunnelDNS {
		t.Fatalf("missing requireTunnelDns decoded to false: %+v", opened.Settings())
	}
}

func TestChangePasswordZeroesOldKeyAndKeepsVaultUsable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, err := Create(path, "first-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := v.AddProfile(testProfile("p1")); err != nil {
		t.Fatal(err)
	}
	oldKey := v.key
	if err := v.ChangePassword("first-password", "second-password"); err != nil {
		t.Fatal(err)
	}
	for _, b := range oldKey {
		if b != 0 {
			t.Fatal("old vault key was not zeroed after ChangePassword")
		}
	}
	if profiles, err := v.Profiles(); err != nil || len(profiles) != 1 {
		t.Fatalf("vault unusable after ChangePassword: profiles=%+v err=%v", profiles, err)
	}
	opened, err := Open(path, "second-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := opened.Profile("p1"); !ok {
		t.Fatal("profile missing after password change")
	}
}

func TestSaveWithFailureDoesNotMutateKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, err := Create(path, "a-good-password")
	if err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalKey := append([]byte(nil), v.key...)
	if err := v.saveWith(v.key, v.salt); err != nil {
		t.Fatal(err)
	}
	v.path = filepath.Join(blocker, "vault.ovpnx")
	newKey := deriveKey("new-password", make([]byte, saltLen))
	if err := v.saveWith(newKey, make([]byte, saltLen)); err == nil {
		t.Fatal("expected save to fail under a file path")
	}
	if !bytes.Equal(v.key, originalKey) {
		t.Fatal("failed save mutated the in-memory key")
	}
}
