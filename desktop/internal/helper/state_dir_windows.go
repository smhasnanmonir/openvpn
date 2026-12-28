//go:build windows

package helper

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func stateDir() string {
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil || base == "" {
		return ""
	}
	return filepath.Join(base, "OpenVPN Desktop")
}
