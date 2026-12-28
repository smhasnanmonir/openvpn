//go:build linux

package vault

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSecretToolTimesOut(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "secret-tool")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	old := rememberTimeout
	rememberTimeout = 100 * time.Millisecond
	defer func() { rememberTimeout = old }()
	start := time.Now()
	if err := SaveRemembered(filepath.Join(dir, "vault.ovpnx"), "pw"); err == nil {
		t.Fatal("expected a timeout error from secret-tool")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("secret-tool was not bounded: %v", elapsed)
	}
	if got := LoadRemembered(filepath.Join(dir, "vault.ovpnx")); got != "" {
		t.Fatalf("LoadRemembered with a hung secret-tool = %q", got)
	}
}
