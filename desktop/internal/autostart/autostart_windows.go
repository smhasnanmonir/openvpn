//go:build windows

package autostart

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// runValueName is a variable so tests can use an isolated value instead of
// overwriting the real user's startup entry.
var runValueName = "OpenVPN Desktop"

// currentExecutable is replaceable in tests.
var currentExecutable = os.Executable

// SetRunValueNameForTest overrides the HKCU Run value name for a test and
// returns a restore function. Tests must use it so they never touch the real
// OpenVPN Desktop startup entry.
func SetRunValueNameForTest(name string) (restore func()) {
	old := runValueName
	runValueName = name
	return func() { runValueName = old }
}

// Supported reports whether the per-user Run key is available.
func Supported() bool { return true }

// Path names the registry value for diagnostics.
func Path() (string, error) { return `HKCU\` + runKey + `\` + runValueName, nil }

// Installed reports whether the Run value exists and still points at this
// executable. A stale value from an older install location is not installed.
func Installed() bool {
	exe, err := currentExecutable()
	if err != nil {
		return false
	}
	return installedFor(exe)
}

func installedFor(exe string) bool {
	if exe == "" {
		return false
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	value, _, err := k.GetStringValue(runValueName)
	if err != nil {
		return false
	}
	target := runValueTarget(value)
	if target == "" {
		return false
	}
	return strings.EqualFold(filepath.Clean(target), filepath.Clean(exe))
}

// runValueTarget extracts the executable path from the quoted Run value.
func runValueTarget(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, `"`) {
		rest := value[1:]
		end := strings.Index(rest, `"`)
		if end < 0 {
			return ""
		}
		return rest[:end]
	}
	if fields := strings.Fields(value); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

// Install writes the per-user Run value. The local data store opens
// automatically at login and the selected profile auto-connects.
func Install(execPath string) (string, error) {
	if !filepath.IsAbs(execPath) {
		return "", fmt.Errorf("autostart needs an absolute executable path, got %q", execPath)
	}
	if strings.ContainsAny(execPath, "\r\n") {
		return "", fmt.Errorf("executable path contains a newline")
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	value := `"` + execPath + `" --autoconnect`
	if err := k.SetStringValue(runValueName, value); err != nil {
		return "", err
	}
	return `HKCU\` + runKey + `\` + runValueName, nil
}

// Remove deletes the Run value. A missing value is not an error.
func Remove() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return nil
	}
	defer k.Close()
	if err := k.DeleteValue(runValueName); err != nil && err != registry.ErrNotExist {
		return err
	}
	return nil
}
