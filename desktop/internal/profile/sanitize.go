package profile

import (
	"sort"
	"strconv"
	"strings"
)

// allowedInlineTags are the only inline blocks a profile may contain. OpenVPN
// resolves file-based PKI options only from these blocks, never from a path,
// so the unprivileged profile cannot make the root helper read a file.
var allowedInlineTags = map[string]bool{
	"ca":               true,
	"cert":             true,
	"key":              true,
	"tls-auth":         true,
	"tls-crypt":        true,
	"tls-crypt-v2":     true,
	"peer-fingerprint": true,
}

// allowedDirectives is the allowlist of client options that are safe for an
// unprivileged profile. Anything not listed here is removed with a warning.
// In particular this excludes every script, plugin, management, log, include,
// environment-policy and arbitrary-file option.
var allowedDirectives = map[string]bool{
	"client":                   true,
	"tls-client":               true,
	"dev":                      true,
	"dev-type":                 true,
	"proto":                    true,
	"remote":                   true,
	"remote-random":            true,
	"remote-random-hostname":   true,
	"resolv-retry":             true,
	"nobind":                   true,
	"persist-key":              true,
	"persist-tun":              true,
	"key-direction":            true,
	"cipher":                   true,
	"data-ciphers":             true,
	"data-ciphers-fallback":    true,
	"auth":                     true,
	"auth-user-pass":           true,
	"auth-user-pass-optional":  true,
	"auth-nocache":             true,
	"auth-retry":               true,
	"askpass":                  true,
	"remote-cert-tls":          true,
	"verify-x509-name":         true,
	"tls-version-min":          true,
	"tls-version-max":          true,
	"tls-cipher":               true,
	"tls-ciphersuites":         true,
	"tls-groups":               true,
	"compress":                 true,
	"comp-lzo":                 true,
	"allow-compression":        true,
	"mute":                     true,
	"mute-replay-warnings":     true,
	"verb":                     true,
	"reneg-sec":                true,
	"keepalive":                true,
	"ping":                     true,
	"ping-restart":             true,
	"ping-exit":                true,
	"connect-retry":            true,
	"connect-retry-max":        true,
	"connect-timeout":          true,
	"server-poll-timeout":      true,
	"hand-window":              true,
	"float":                    true,
	"fragment":                 true,
	"mssfix":                   true,
	"tun-mtu":                  true,
	"tun-mtu-extra":            true,
	"sndbuf":                   true,
	"rcvbuf":                   true,
	"explicit-exit-notify":     true,
	"redirect-gateway":         true,
	"redirect-private":         true,
	"route":                    true,
	"route-ipv6":               true,
	"route-gateway":            true,
	"route-metric":             true,
	"route-nopull":             true,
	"block-ipv6":               true,
	"pull":                     true,
	"dhcp-option":              true,
	"block-outside-dns":        true,
	"register-dns":             true,
	"static-challenge":         true,
	"setenv":                   true,
	"setenv-safe":              true,
	"push-peer-info":           true,
	"peer-fingerprint":         true,
	"http-proxy":               true,
	"socks-proxy":              true,
	"http-proxy-option":        true,
	"allow-recursive-routing":  true,
	"ifconfig-nowarn":          true,
	"topology":                 true,
	"inactive":                 true,
	"tun-ipv6":                 true,
	"allow-pull-fqdn":          true,
	"machine-readable-output":  true,
	"client-cert-not-required": true,
}

// SanitizeConfig removes every directive that is not on the client allowlist,
// along with invalid lines and non-inline file references. It returns the
// cleaned profile and the sorted names of removed directives.
func SanitizeConfig(config string) (string, []string) {
	entries, trailing := scanConfig(config)
	out := make([]string, 0, len(entries))
	removed := map[string]bool{}
	for _, entry := range entries {
		switch entry.kind {
		case entryInvalid:
			removed["invalid line"] = true
			continue
		case entryBlock:
			if allowedInlineTags[entry.tag] && entry.closed {
				out = append(out, entry.raw...)
			} else {
				removed["<"+entry.tag+">"] = true
			}
			continue
		}
		if len(entry.args) == 0 {
			// Keep blank lines and comments.
			out = append(out, entry.raw...)
			continue
		}
		if keep, key := sanitizeDirective(entry.args); keep {
			out = append(out, entry.raw...)
		} else {
			removed[key] = true
		}
	}
	names := make([]string, 0, len(removed))
	for name := range removed {
		names = append(names, name)
	}
	sort.Strings(names)
	clean := joinConfig(out, trailing)
	return WithTLSVersionFloor(clean, "1.2"), names
}

func sanitizeDirective(args []string) (bool, string) {
	name := strings.ToLower(args[0])
	if !allowedDirectives[name] {
		return false, name
	}
	switch name {
	case "setenv", "setenv-safe":
		if !allowedSetenv(args) {
			if len(args) > 1 && strings.EqualFold(args[1], "opt") {
				return false, "setenv opt"
			}
			return false, name
		}
	case "auth-user-pass", "askpass":
		// Only the bare forms are allowed; credentials and key passphrases
		// come from the client's management connection.
		if len(args) != 1 {
			return false, name
		}
	case "ca", "cert", "key", "tls-auth", "tls-crypt", "tls-crypt-v2":
		// These options must be supplied as inline <tag> blocks, never paths.
		return false, name
	case "peer-fingerprint":
		if len(args) != 2 {
			return false, name
		}
	case "dev":
		if len(args) < 2 {
			return false, name
		}
		v := strings.ToLower(args[1])
		if strings.HasPrefix(v, "tap") || v == "null" {
			return false, name
		}
	case "dev-type":
		if len(args) != 2 || !strings.EqualFold(args[1], "tun") {
			return false, name
		}
	case "verify-x509-name":
		if !validVerifyX509NameArgs(args) {
			return false, name
		}
	case "cipher", "data-ciphers", "data-ciphers-fallback", "auth":
		if len(args) < 2 || containsNone(args[1:]) {
			return false, name
		}
	case "http-proxy":
		if len(args) != 3 || !validProxyHost(args[1]) || !validPort(args[2]) {
			return false, name
		}
	case "socks-proxy":
		if len(args) == 2 {
			if !validProxyHost(args[1]) {
				return false, name
			}
		} else if len(args) != 3 || !validProxyHost(args[1]) || !validPort(args[2]) {
			return false, name
		}
	case "http-proxy-option":
		if !validHTTPProxyOption(args) {
			return false, name
		}
	}
	return true, ""
}

func allowedSetenv(args []string) bool {
	// OpenVPN setenv names are case-sensitive on Unix and case-insensitive on
	// Windows; treat the deny/allow checks case-insensitively.
	if len(args) < 2 || len(args) > 3 {
		return false
	}
	name := strings.ToUpper(args[1])
	if strings.HasPrefix(name, "OPENVPN_DESKTOP_") || strings.HasPrefix(name, "DESKTOP_") {
		return false
	}
	if name == "CLIENT_CERT" {
		return len(args) == 2 || len(args) == 3
	}
	if name == "PUSH_PEER_INFO" {
		return len(args) == 2
	}
	return strings.HasPrefix(name, "UV_")
}

func validVerifyX509NameArgs(args []string) bool {
	if len(args) < 2 || len(args) > 3 || strings.TrimSpace(args[1]) == "" {
		return false
	}
	if len(args) == 3 {
		switch args[2] {
		case "subject", "name", "name-prefix":
		default:
			return false
		}
	}
	return true
}

func containsNone(values []string) bool {
	for _, value := range values {
		for _, entry := range strings.Split(value, ":") {
			if strings.EqualFold(strings.TrimSpace(entry), "none") {
				return true
			}
		}
	}
	return false
}

func validProxyHost(host string) bool {
	if host == "" {
		return false
	}
	switch strings.ToLower(host) {
	case "auto", "auto-nct", "stdin":
		return false
	}
	return true
}

func validPort(port string) bool {
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n <= 65535
}

func validHTTPProxyOption(args []string) bool {
	if len(args) < 3 || len(args) > 4 {
		return false
	}
	switch strings.ToUpper(args[1]) {
	case "VERSION", "AGENT":
		return len(args) == 3
	case "EXT1", "EXT2", "CUSTOM-HEADER":
		return len(args) == 3 || len(args) == 4
	default:
		return false
	}
}
