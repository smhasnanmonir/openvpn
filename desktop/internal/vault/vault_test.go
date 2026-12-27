package vault

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

func TestVaultRecoveryKeyUnlockAndSetPassword(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	v, key, err := CreateWithRecovery(path, "first-password")
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.ReplaceAll(key, "-", "")) != 32 {
		t.Fatalf("recovery key has unexpected shape: %q", key)
	}
	if err := v.AddProfile(testProfile("p1")); err != nil {
		t.Fatal(err)
	}
	v.Lock()

	// Lowercase and spaces are accepted so a typed copy still works.
	lax := strings.ToLower(strings.ReplaceAll(key, "-", " "))
	opened, err := OpenWithRecovery(path, lax)
	if err != nil {
		t.Fatalf("OpenWithRecovery: %v", err)
	}
	if profiles, err := opened.Profiles(); err != nil || len(profiles) != 1 || profiles[0].ID != "p1" {
		t.Fatalf("profiles = %+v, err = %v", profiles, err)
	}

	wrong := "AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA"
	if _, err := OpenWithRecovery(path, wrong); !errors.Is(err, ErrWrongRecoveryKey) {
		t.Fatalf("wrong key error = %v, want ErrWrongRecoveryKey", err)
	}
	if _, err := OpenWithRecovery(path, "not-a-key"); !errors.Is(err, ErrWrongRecoveryKey) {
		t.Fatalf("malformed key error = %v, want ErrWrongRecoveryKey", err)
	}

	if err := opened.SetPassword("second-password"); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	if _, err := Open(path, "first-password"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("old password still works: %v", err)
	}
	if _, err := Open(path, "second-password"); err != nil {
		t.Fatalf("new password does not work: %v", err)
	}
	// The recovery key keeps working after a password reset.
	if _, err := OpenWithRecovery(path, key); err != nil {
		t.Fatalf("recovery key stopped working after SetPassword: %v", err)
	}
	if err := opened.ChangePassword("second-password", "third-password"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	if _, err := Open(path, "third-password"); err != nil {
		t.Fatalf("third password does not work: %v", err)
	}
	if _, err := OpenWithRecovery(path, key); err != nil {
		t.Fatalf("recovery key stopped working after ChangePassword: %v", err)
	}
}

func TestVaultLegacyFormatStillOpensAndCanChangePassword(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.ovpnx")
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		t.Fatal(err)
	}
	key := deriveKey("legacy-password", salt)
	data := newData()
	data.Profiles["p1"] = testProfile("p1")
	plain, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, nonceLen)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	buf.WriteString(magic)
	buf.WriteByte(formatV1Byte)
	buf.Write(salt)
	buf.Write(nonce)
	buf.Write(gcm.Seal(nil, nonce, plain, v1AAD()))
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	v, err := Open(path, "legacy-password")
	if err != nil {
		t.Fatalf("legacy Open: %v", err)
	}
	if profiles, err := v.Profiles(); err != nil || len(profiles) != 1 {
		t.Fatalf("legacy profiles = %+v, err = %v", profiles, err)
	}
	if _, err := OpenWithRecovery(path, "AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AAAA"); !errors.Is(err, ErrRecoveryUnsupported) {
		t.Fatalf("legacy recovery error = %v, want ErrRecoveryUnsupported", err)
	}
	if err := v.SetPassword("new-password"); !errors.Is(err, ErrRecoveryUnsupported) {
		t.Fatalf("legacy SetPassword error = %v, want ErrRecoveryUnsupported", err)
	}
	if err := v.ChangePassword("legacy-password", "new-legacy-password"); err != nil {
		t.Fatalf("legacy ChangePassword: %v", err)
	}
	if _, err := Open(path, "new-legacy-password"); err != nil {
		t.Fatalf("legacy new password: %v", err)
	}
}
