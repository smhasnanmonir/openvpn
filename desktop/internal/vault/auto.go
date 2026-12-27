package vault

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// AutoKeyPath is the fallback key file used when the platform has no
// credential store. It is only created with 0600 permissions next to the
// data file; on Windows the key is kept in a DPAPI-protected blob instead.
func AutoKeyPath(vaultPath string) string { return vaultPath + ".key" }

// EnsureDataDir creates dir and applies the platform's private permissions.
func EnsureDataDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	return secureDataDir(dir)
}

// OpenOrCreate opens the local store automatically. There is no master
// password: a random key is kept in the OS credential store (DPAPI on Windows,
// libsecret on Linux) or a private key file fallback, so the user cannot be
// locked out. If an older password-protected data file cannot be opened, it is
// preserved as a dated .locked-backup-* file and a fresh store is started.
func OpenOrCreate(path string) (*Vault, error) {
	if err := EnsureDataDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	// Repair ACLs on files created by older versions whose directory lacked
	// inheritable ACEs, otherwise reading/renaming them fails with access
	// denied on Windows.
	_ = repairFileAccess(path)
	_ = repairFileAccess(RememberPath(path))
	_ = repairFileAccess(AutoKeyPath(path))

	if Exists(path) {
		if pass := loadAutoSecret(path); pass != "" {
			if v, err := Open(path, pass); err == nil {
				return v, nil
			}
		}
		if err := backupExisting(path); err != nil {
			return nil, err
		}
	}
	pass, err := randomPassphrase()
	if err != nil {
		return nil, err
	}
	v, err := Create(path, pass)
	if err != nil {
		return nil, err
	}
	if err := saveAutoSecret(path, pass); err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("save local key: %w", err)
	}
	return v, nil
}

func loadAutoSecret(vaultPath string) string {
	if RememberSupported() {
		if secret := LoadRemembered(vaultPath); secret != "" {
			return secret
		}
	}
	raw, err := os.ReadFile(AutoKeyPath(vaultPath))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func saveAutoSecret(vaultPath, secret string) error {
	if RememberSupported() {
		if err := SaveRemembered(vaultPath, secret); err == nil {
			_ = repairFileAccess(RememberPath(vaultPath))
			return nil
		}
	}
	keyPath := AutoKeyPath(vaultPath)
	if err := os.WriteFile(keyPath, []byte(secret+"\n"), 0o600); err != nil {
		return err
	}
	_ = os.Chmod(keyPath, 0o600)
	_ = repairFileAccess(keyPath)
	return nil
}

func clearAutoSecret(vaultPath string) {
	if RememberSupported() {
		_ = ClearRemembered(vaultPath)
	}
	_ = os.Remove(RememberPath(vaultPath))
	_ = os.Remove(AutoKeyPath(vaultPath))
}

func randomPassphrase() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func backupExisting(path string) error {
	backup := path + ".locked-backup-" + time.Now().Format("20060102-150405")
	if err := os.Rename(path, backup); err != nil {
		return fmt.Errorf("back up old data file: %w", err)
	}
	_ = os.Chmod(backup, 0o600)
	clearAutoSecret(path)
	return nil
}
