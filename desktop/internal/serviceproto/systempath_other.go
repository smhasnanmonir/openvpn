//go:build !windows

package serviceproto

import "runtime"

func defaultSystemPath() (string, error) {
	if runtime.GOOS == "darwin" {
		return "/Library/Application Support/OpenVPN Desktop/service.json", nil
	}
	return "/etc/openvpn-desktop/service.json", nil
}
