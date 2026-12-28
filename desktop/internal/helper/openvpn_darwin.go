//go:build darwin

package helper

import (
	"fmt"
	"os"
)

// findOpenVPN prefers the root-owned copy made by the installer. Every
// candidate must be root-owned with root-owned, non-writable parent
// directories; a Homebrew binary under user-owned /opt/homebrew or /usr/local
// can never be trusted or run as root by the daemon. OPENVPN_DESKTOP_OPENVPN
// is deliberately ignored.
func findOpenVPN() (string, error) {
	candidates := []string{
		"/Library/Application Support/OpenVPN Desktop/bin/openvpn",
		"/usr/local/sbin/openvpn",
		"/opt/homebrew/sbin/openvpn",
		"/usr/local/bin/openvpn",
		"/opt/homebrew/bin/openvpn",
	}
	var lastErr error
	for _, p := range candidates {
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if err := checkTrusted(p); err != nil {
			lastErr = fmt.Errorf("%s cannot be trusted: %w; run the installer so it makes a root-owned copy with root-owned dependencies", p, err)
			continue
		}
		return p, nil
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", fmt.Errorf("openvpn was not found; install OpenVPN 2.7+ (Homebrew or official) and run the installer")
}
