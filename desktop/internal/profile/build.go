package profile

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
)

// BuildOptions carries the per-connection policy decisions.
type BuildOptions struct {
	Settings    settings.Settings
	FallbackDNS []string
}

// BuildRuntimeConfig produces the hardened configuration handed to OpenVPN.
// It re-validates trust (so an old vault entry cannot bypass a newer policy),
// removes profile scripts and management options, and applies the user's MTU,
// compression, cipher, DNS and split-tunnel policies.
func BuildRuntimeConfig(stored string, opts BuildOptions) (string, error) {
	trust := ValidateTrust(stored)
	if !trust.Allowed {
		return "", errors.New(trust.Message)
	}
	if err := ValidateNoDisabledCrypto(stored); err != nil {
		return "", err
	}
	if err := ValidateVerifyX509Name(stored); err != nil {
		return "", err
	}
	if err := ValidateNoExternalFiles(stored); err != nil {
		return "", err
	}
	if hasDirective(stored, "server", "tls-server") {
		return "", errors.New("this is an OpenVPN server profile, not a client profile")
	}
	if m, _, ok, err := modeDirective(stored); err == nil && ok && strings.EqualFold(m, "server") {
		return "", errors.New("this is an OpenVPN server profile, not a client profile")
	}
	if err := validateTunOnly(stored); err != nil {
		return "", err
	}

	clean, _ := SanitizeConfig(stored)
	if err := ValidateNoExternalFiles(clean); err != nil {
		return "", err
	}
	clean = WithServerCertificateUsage(clean)
	clean = WithTLSVersionFloor(clean, "1.2")
	// A client profile must be a TLS client on a TUN device. Fill in the two
	// directives providers sometimes leave implicit instead of failing later
	// with an unhelpful OpenVPN error.
	if hasDirective(clean, "server", "tls-server") {
		return "", errors.New("this is an OpenVPN server profile, not a client profile")
	}
	if !hasDirective(clean, "client", "tls-client") {
		clean = appendLines(clean, "client")
	}
	if !hasDirective(clean, "dev") {
		clean = appendLines(clean, "dev tun")
	}

	if mtu, ok := opts.Settings.MtuMode.MTU(); ok {
		clean = WithTunMtuOverride(clean, mtu)
	}

	switch opts.Settings.Compression {
	case settings.CompressionStrict:
		clean = WithStrictCompressionPolicy(clean)
	default:
		clean = WithCompatibilityCompressionPolicy(clean)
	}

	switch opts.Settings.Cipher {
	case settings.CipherAEADOnly:
		if err := ValidateAEADOnly(clean); err != nil {
			return "", err
		}
		clean = WithAEADOnlyPushPolicy(clean)
	}

	var err error
	clean, err = applySplitTunnel(clean, opts.Settings)
	if err != nil {
		return "", err
	}

	// Security and reliability defaults. The helper re-applies the ones that
	// affect process behaviour so a tampered config cannot remove them. DNS
	// policy is delivered by the helper's own protected channel, not through
	// server- or profile-controlled environment; ignore any server-pushed
	// setenv-safe option (leading whitespace is stripped before pull-filter
	// matches, and a case-sensitive byte prefix is used).
	clean = appendLines(clean,
		`pull-filter ignore "setenv-safe"`,
		"auth-nocache",
		"persist-key",
		"nobind",
		"verb 4",
	)
	if !hasDirective(clean, "keepalive", "ping-restart", "ping") {
		clean = appendLines(clean, "keepalive 10 120")
	}
	if !hasDirective(clean, "resolv-retry") {
		clean = appendLines(clean, "resolv-retry infinite")
	}
	clean = removeDirectives(clean, "connect-retry", "connect-retry-max", "connect-timeout")
	clean = appendLines(clean, "connect-retry 5 60", "connect-retry-max 6")

	return clean, nil
}

func applySplitTunnel(config string, s settings.Settings) (string, error) {
	if s.SplitTunnel == settings.SplitOff && !s.LanBypass {
		return config, nil
	}
	cidrs, err := settings.ParseCIDRList(s.SplitTunnelCIDRs)
	if err != nil {
		return "", err
	}
	if s.SplitTunnel != settings.SplitOff && len(cidrs) == 0 {
		return "", errors.New("split tunneling is enabled but no networks are listed")
	}

	switch s.SplitTunnel {
	case settings.SplitInclude:
		// Do not install a default route; only the listed networks go through
		// the tunnel. Server-pushed routes still apply (they are the provider's
		// own internal networks), which is the conservative choice.
		config = removeDirectives(config, "redirect-gateway", "redirect-gateway-ipv6")
		config = appendLines(config,
			`pull-filter ignore "redirect-gateway"`,
			`pull-filter ignore "redirect-gateway-ipv6"`,
		)
		for _, c := range cidrs {
			if isIPv6CIDR(c) {
				config = appendLines(config, "route-ipv6 "+c)
			} else {
				config = appendLines(config, "route "+c)
			}
		}
	case settings.SplitExclude:
		for _, c := range cidrs {
			if isIPv6CIDR(c) {
				config = appendLines(config, "route-ipv6 "+c+" net_gateway")
			} else {
				config = appendLines(config, "route "+c+" net_gateway")
			}
		}
	}

	if s.LanBypass {
		lan := []string{
			"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16",
			"fc00::/7", "fe80::/10",
		}
		for _, c := range lan {
			if isIPv6CIDR(c) {
				config = appendLines(config, "route-ipv6 "+c+" net_gateway")
			} else {
				config = appendLines(config, "route "+c+" net_gateway")
			}
		}
	}
	return config, nil
}

func validateTunOnly(config string) error {
	entries, _, err := scanConfig(config)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.kind != entryLine || len(e.args) < 2 {
			continue
		}
		name := e.args[0]
		value := strings.ToLower(e.args[1])
		switch name {
		case "dev":
			if strings.HasPrefix(value, "tap") {
				return errors.New("this profile uses a TAP device, but the desktop client only supports TUN profiles")
			}
			if value == "null" {
				return errors.New("this profile uses dev null, not a real tunnel")
			}
		case "dev-type":
			if strings.HasPrefix(value, "tap") {
				return errors.New("this profile uses dev-type tap, but the desktop client only supports TUN profiles")
			}
		}
	}
	return nil
}

func modeDirective(config string) (value string, found bool, ok bool, err error) {
	entries, _, err := scanConfig(config)
	if err != nil {
		return "", false, false, err
	}
	for _, e := range entries {
		if e.kind == entryInvalid {
			return "", false, false, e.err
		}
		if e.kind == entryLine && len(e.args) >= 2 && e.args[0] == "mode" {
			return e.args[1], true, true, nil
		}
	}
	return "", false, true, nil
}

func isIPv6CIDR(c string) bool { return strings.Contains(c, ":") }

func boolFlag(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// WithTLSVersionFloor enforces a minimum TLS version. A profile directive at
// or above the floor is kept; lower ones are removed. If no directive reaches
// the floor, tls-version-min <floor> is appended. It is idempotent.
func WithTLSVersionFloor(config, floor string) string {
	entries, trailing, err := scanConfig(config)
	if err != nil {
		return ""
	}
	out := make([]string, 0, len(entries))
	floorNum := tlsVersionNumber(floor)
	haveFloor := false
	changed := false
	for _, entry := range entries {
		if entry.kind == entryLine && len(entry.args) >= 2 && entry.args[0] == "tls-version-min" {
			n := tlsVersionNumber(entry.args[1])
			if n >= floorNum && n > 0 {
				haveFloor = true
				out = append(out, entry.raw...)
			} else {
				changed = true
			}
			continue
		}
		out = append(out, entry.raw...)
	}
	if haveFloor {
		if !changed {
			return config
		}
		return joinConfig(out, trailing)
	}
	return appendLines(joinConfig(out, trailing), "tls-version-min "+floor)
}

func tlsVersionNumber(v string) int {
	parts := strings.SplitN(strings.TrimSpace(v), ".", 3)
	if len(parts) < 2 {
		return -1
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return -1
	}
	return major*100 + minor
}

// RuntimeWarnings returns the leak warnings the UI must show for the current
// settings. An empty slice means no policy lets traffic outside the tunnel.
func RuntimeWarnings(s settings.Settings) []string {
	var out []string
	switch s.SplitTunnel {
	case settings.SplitInclude:
		out = append(out, "Only the listed networks use the VPN. Traffic to every other "+
			"destination bypasses the tunnel and can expose your IP address. DNS may also use the "+
			"underlying resolver unless the selected networks include it.")
	case settings.SplitExclude:
		out = append(out, "The listed networks bypass the VPN. Their traffic is not protected "+
			"and can expose your IP address.")
	}
	if s.LanBypass && s.SplitTunnel == settings.SplitOff {
		out = append(out, "Local network (LAN) bypass is on: private-range traffic does not use the tunnel.")
	}
	if s.KillSwitch {
		out = append(out, "Kill switch is on. While the app holds the firewall, traffic outside the "+
			"tunnel is blocked. If the app crashes, run the included recovery command to restore networking.")
	}
	if !s.RequireTunnelDNS {
		out = append(out, "\"Require tunnel DNS\" is off. If the server pushes no DNS resolver, "+
			"the system resolver is used and your DNS queries can leak.")
	}
	if s.Compression == settings.CompressionCompatibility {
		out = append(out, "Compression compatibility is on for provider support. Prefer Strict when "+
			"your provider does not require compression.")
	}
	switch s.PerAppMode {
	case settings.PerAppInclude:
		out = append(out, "Per-app split tunneling: only the selected applications use the VPN. "+
			"Every other application bypasses the tunnel and can expose your IP address. The system "+
			"resolver is kept on the VPN path so its DNS does not leak to the ISP; apps using their "+
			"own DoH/DoT follow the per-app rule. A newly started app is moved into the rule within "+
			"about a second.")
	case settings.PerAppExclude:
		out = append(out, "Per-app split tunneling: the selected applications bypass the VPN. "+
			"Their traffic is not protected and can expose your IP address. System-resolver DNS stays "+
			"on the VPN path; apps using their own DoH/DoT follow the per-app rule. A newly started app "+
			"is moved into the rule within about a second.")
	}
	return out
}

// EffectiveMTULabel is shown in connection details.
func EffectiveMTULabel(s settings.Settings) string {
	if mtu, ok := s.MtuMode.MTU(); ok {
		return strconv.Itoa(mtu)
	}
	return "server-pushed"
}

// FormatCIDRs renders the parsed list for the UI.
func FormatCIDRs(raw string) string {
	list, err := settings.ParseCIDRList(raw)
	if err != nil {
		return ""
	}
	return fmt.Sprint(strings.Join(list, ", "))
}
