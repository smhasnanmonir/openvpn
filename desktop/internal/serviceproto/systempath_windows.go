//go:build windows

package serviceproto

import (
	"fmt"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func defaultSystemPath() (string, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil || base == "" {
		return "", fmt.Errorf("locate ProgramData: %w", err)
	}
	return filepath.Join(base, "OpenVPN Desktop", "service.json"), nil
}
