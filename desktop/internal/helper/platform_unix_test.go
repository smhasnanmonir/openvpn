//go:build !windows

package helper

import (
	"strings"
	"testing"
)

func TestPlatformRunArgsUnix(t *testing.T) {
	args := platformRunArgs("/usr/lib/openvpn-desktop-helper", "/var/lib/openvpn-desktop/run-1/policy.json")
	joined := strings.Join(args, "\n")
	for _, want := range []string{
		"--script-security\n2",
		"--route-up\n/usr/lib/openvpn-desktop-helper dns-up --policy /var/lib/openvpn-desktop/run-1/policy.json",
		"--down\n/usr/lib/openvpn-desktop-helper dns-down --policy /var/lib/openvpn-desktop/run-1/policy.json",
		"--down-pre",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("unix argv missing %q:\n%s", want, joined)
		}
	}
	env := minimalEnv(runOptions{requireDNS: true, fallbackDNS: "1.1.1.1", fullDNS: true, killSwitch: true, allowLAN: true})
	for _, entry := range env {
		if strings.HasPrefix(entry, "OPENVPN_DESKTOP_") || strings.HasPrefix(entry, "DESKTOP_") {
			t.Fatalf("policy leaked into the OpenVPN environment: %q", entry)
		}
	}
	if got := openVPNScriptQuote("/Library/Application Support/OpenVPN Desktop/helper"); got != `"/Library/Application Support/OpenVPN Desktop/helper"` {
		t.Fatalf("quote = %q", got)
	}
}
