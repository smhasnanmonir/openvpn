//go:build windows

package vault

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureDataDirRepairsProtectedDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sid, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	// Reproduce the old layout: a protected directory whose ACEs do not
	// inherit, so files created inside get an unusable (empty) DACL.
	if err := applyDACL(dir, "D:P(A;;FA;;;SY)(A;;FA;;;"+sid+")"); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(dir, "old.ovpnx")
	if err := os.WriteFile(oldFile, []byte("old"), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	if err := EnsureDataDir(dir); err != nil {
		t.Fatalf("EnsureDataDir: %v", err)
	}
	if err := repairFileAccess(oldFile); err != nil {
		t.Fatalf("repairFileAccess: %v", err)
	}
	if got, err := os.ReadFile(oldFile); err != nil || string(got) != "old" {
		t.Fatalf("old file read = %q, err = %v", got, err)
	}
	newFile := filepath.Join(dir, "new.ovpnx")
	if err := os.WriteFile(newFile, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(newFile); err != nil || string(got) != "new" {
		t.Fatalf("new file read = %q, err = %v", got, err)
	}
}
