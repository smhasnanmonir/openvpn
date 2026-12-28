//go:build windows

package vault

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestRememberedRoundTripAndClear(t *testing.T) {
	dir := t.TempDir()
	vaultPath := filepath.Join(dir, "vault.ovpnx")
	if err := SaveRemembered(vaultPath, "s3cret-pass"); err != nil {
		t.Fatal(err)
	}
	if got := LoadRemembered(vaultPath); got != "s3cret-pass" {
		t.Fatalf("LoadRemembered = %q", got)
	}
	if err := ClearRemembered(vaultPath); err != nil {
		t.Fatal(err)
	}
	if got := LoadRemembered(vaultPath); got != "" {
		t.Fatalf("LoadRemembered after clear = %q", got)
	}
	if _, err := os.Stat(RememberPath(vaultPath)); !os.IsNotExist(err) {
		t.Fatalf("remembered file still exists after clear: %v", err)
	}
}

func TestLoadRememberedLegacyWithoutEntropy(t *testing.T) {
	dir := t.TempDir()
	vaultPath := filepath.Join(dir, "vault.ovpnx")
	in := []byte("legacy-pass")
	inBlob := windows.DataBlob{Size: uint32(len(in)), Data: &in[0]}
	var out windows.DataBlob
	if err := windows.CryptProtectData(&inBlob, nil, nil, 0, nil, 0, &out); err != nil {
		t.Fatal(err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	blob := append([]byte(nil), unsafe.Slice(out.Data, out.Size)...)
	if err := os.WriteFile(RememberPath(vaultPath), blob, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadRemembered(vaultPath); got != "legacy-pass" {
		t.Fatalf("legacy blob did not load: %q", got)
	}
	migrated, err := os.ReadFile(RememberPath(vaultPath))
	if err != nil {
		t.Fatal(err)
	}
	inBlob2 := windows.DataBlob{Size: uint32(len(migrated)), Data: &migrated[0]}
	entropyBlob2 := windows.DataBlob{Size: uint32(len(rememberEntropy)), Data: &rememberEntropy[0]}
	var out2 windows.DataBlob
	if err := windows.CryptUnprotectData(&inBlob2, nil, &entropyBlob2, 0, nil, 0, &out2); err != nil {
		t.Fatalf("legacy blob was not migrated to the entropy format: %v", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out2.Data)))
	if got := string(unsafe.Slice(out2.Data, out2.Size)); got != "legacy-pass" {
		t.Fatalf("migrated blob decrypts to %q", got)
	}
}
