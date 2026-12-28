//go:build windows

package vault

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProtectPrivateDirKeepsChildrenAccessible(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	childFile := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(childFile, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	childDir := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(childDir, 0o700); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(childDir, "keep.txt")
	if err := os.WriteFile(nested, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := protectPrivateDir(dir); err != nil {
		t.Fatalf("protectPrivateDir: %v", err)
	}

	if data, err := os.ReadFile(childFile); err != nil || string(data) != "original" {
		t.Fatalf("existing child file became unreadable: data=%q err=%v", data, err)
	}
	if err := os.WriteFile(childFile, []byte("updated"), 0o600); err != nil {
		t.Fatalf("existing child file became unwritable: %v", err)
	}
	if data, err := os.ReadFile(nested); err != nil || string(data) != "keep" {
		t.Fatalf("nested child file became unreadable: data=%q err=%v", data, err)
	}
	created := filepath.Join(childDir, "new.txt")
	if err := os.WriteFile(created, []byte("new"), 0o600); err != nil {
		t.Fatalf("new child file could not be created: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("protected directory could not be deleted: %v", err)
	}
}
