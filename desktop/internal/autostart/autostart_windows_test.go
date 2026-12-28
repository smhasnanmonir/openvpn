//go:build windows

package autostart

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolateRunValue gives each test its own Run value name and removes it at the
// end, so tests never overwrite the real OpenVPN Desktop startup entry.
func isolateRunValue(t *testing.T) {
	t.Helper()
	oldName := runValueName
	oldExe := currentExecutable
	runValueName = fmt.Sprintf("OpenVPN Desktop Test %d", os.Getpid())
	t.Cleanup(func() {
		_ = Remove()
		runValueName = oldName
		currentExecutable = oldExe
	})
}

func TestWindowsRunValue(t *testing.T) {
	isolateRunValue(t)
	exe := filepath.Join(t.TempDir(), "OpenVPN Desktop.exe")
	currentExecutable = func() (string, error) { return exe, nil }
	path, err := Install(exe)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "CurrentVersion\\Run") {
		t.Fatalf("path = %q", path)
	}
	if !Installed() {
		t.Fatal("Run value was not installed")
	}
	if err := Remove(); err != nil {
		t.Fatal(err)
	}
	if Installed() {
		t.Fatal("Run value was not removed")
	}
}

func TestWindowsInstalledChecksTargetPath(t *testing.T) {
	isolateRunValue(t)
	dir := t.TempDir()
	exe := filepath.Join(dir, "OpenVPN Desktop.exe")
	other := filepath.Join(dir, "Other", "OpenVPN Desktop.exe")
	if _, err := Install(exe); err != nil {
		t.Fatal(err)
	}
	if !installedFor(exe) {
		t.Fatal("installed path should match")
	}
	if installedFor(other) {
		t.Fatal("a Run value pointing at another executable must not count as installed")
	}
	// Windows paths compare case-insensitively.
	if !installedFor(strings.ToUpper(exe)) {
		t.Fatal("installed comparison should be case-insensitive")
	}
}

func TestWindowsRejectsRelativePath(t *testing.T) {
	isolateRunValue(t)
	if _, err := Install("openvpn-desktop.exe"); err == nil {
		t.Fatal("expected a relative-path error")
	}
}
