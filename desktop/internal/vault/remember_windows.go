//go:build windows

package vault

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// rememberEntropy is a public constant. It only stops casual CryptUnprotectData
// calls from other apps; it does not protect against malware running as the
// same user (P12).
var rememberEntropy = []byte("openvpn-desktop.vault.remember.v1")

// RememberSupported reports whether the auto-open secret can be stored. Windows
// uses DPAPI: the blob is encrypted with the logged-in user's profile key, so
// another account (or a copied disk) cannot read it. The entropy is a public
// constant and is not a secret.
func RememberSupported() bool { return true }

// SaveRemembered stores the auto-open secret for this user. The write is atomic
// and the plaintext buffer is zeroed afterwards (D26).
func SaveRemembered(vaultPath, password string) error {
	in := []byte(password)
	defer zeroBytes(in)
	if len(in) == 0 {
		return removeRemembered(vaultPath)
	}
	inBlob := windows.DataBlob{Size: uint32(len(in)), Data: &in[0]}
	entropyBlob := windows.DataBlob{Size: uint32(len(rememberEntropy)), Data: &rememberEntropy[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&inBlob, nil, &entropyBlob, 0, nil, 0, &out); err != nil {
		return err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	blob := unsafe.Slice(out.Data, out.Size)
	return writeAtomic(RememberPath(vaultPath), blob, 0o600)
}

// LoadRemembered returns the stored password, or "" when there is none or it
// cannot be decrypted by this user.
func LoadRemembered(vaultPath string) string {
	blob, err := os.ReadFile(RememberPath(vaultPath))
	if err != nil || len(blob) == 0 {
		return ""
	}
	data, ok := unprotectRemembered(blob, true)
	legacy := false
	if !ok {
		// Backward compatibility for blobs written before the entropy was added.
		data, ok = unprotectRemembered(blob, false)
		legacy = ok
	}
	if !ok {
		return ""
	}
	pass := string(data)
	zeroBytes(data)
	if legacy {
		// Migrate legacy blobs to the entropy-bound format (P12).
		_ = SaveRemembered(vaultPath, pass)
	}
	return pass
}

func unprotectRemembered(blob []byte, withEntropy bool) ([]byte, bool) {
	inBlob := windows.DataBlob{Size: uint32(len(blob)), Data: &blob[0]}
	var entropy *windows.DataBlob
	if withEntropy {
		eb := windows.DataBlob{Size: uint32(len(rememberEntropy)), Data: &rememberEntropy[0]}
		entropy = &eb
	}
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&inBlob, nil, entropy, 0, nil, 0, &out); err != nil {
		return nil, false
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	plain := unsafe.Slice(out.Data, out.Size)
	data := append([]byte(nil), plain...)
	zeroBytes(plain)
	return data, true
}

// ClearRemembered deletes the stored password.
func ClearRemembered(vaultPath string) error { return removeRemembered(vaultPath) }
