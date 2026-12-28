package profile

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
)

// ParseResult is the non-secret information extracted from a profile plus the
// cleanup the importer must perform.
type ParseResult struct {
	Metadata     model.ProfileMetadata
	ExternalRefs []string
	Warnings     []string
	Dev          string
}

var inlineTags = map[string]bool{
	"ca":               true,
	"cert":             true,
	"key":              true,
	"tls-auth":         true,
	"tls-crypt":        true,
	"tls-crypt-v2":     true,
	"peer-fingerprint": true,
}

var refDirectives = map[string]bool{
	"ca":           true,
	"cert":         true,
	"key":          true,
	"tls-auth":     true,
	"tls-crypt":    true,
	"tls-crypt-v2": true,
	"askpass":      true,
}

var scriptDirectives = map[string]bool{
	"up":                    true,
	"down":                  true,
	"up-restart":            true,
	"up-delay":              true,
	"route-up":              true,
	"route-pre-down":        true,
	"down-pre":              true,
	"ipchange":              true,
	"iproute":               true,
	"iproute-pre-down":      true,
	"script-security":       true,
	"tls-verify":            true,
	"auth-user-pass-verify": true,
	"client-connect":        true,
	"client-disconnect":     true,
	"learn-address":         true,
	"client-crresponse":     true,
	"tls-crypt-v2-verify":   true,
	"dns-updown":            true,
}

// Parse extracts metadata and external file references. It rejects profile
// includes, plugins, disabled crypto, scripts and TAP devices because the
// desktop client can only run a TUN client with a fully self-contained
// configuration.
func Parse(config, fileName string) (ParseResult, error) {
	var res ParseResult
	md := &res.Metadata
	md.ProfileName = strings.TrimSuffix(fileName, ".ovpn")
	inline := map[string]bool{}
	authUserPass := false
	askpass := false
	proto := "udp"
	hasRemote := false

	if err := ValidateNoDisabledCrypto(config); err != nil {
		return res, err
	}
	if err := ValidateVerifyX509Name(config); err != nil {
		return res, err
	}

	entries, _, scanErr := scanConfig(config)
	if scanErr != nil {
		return res, scanErr
	}
	for _, entry := range entries {
		switch entry.kind {
		case entryInvalid:
			return res, fmt.Errorf("invalid configuration line %d: %v", entry.line, entry.err)
		case entryBlock:
			if !entry.closed {
				return res, fmt.Errorf("inline <%s> block is missing its </%s> end tag", entry.tag, entry.tag)
			}
			if inlineTags[entry.tag] {
				inline[entry.tag] = true
			}
			if entry.tag == "auth-user-pass" {
				// Inline credentials are detected so the UI asks for a login,
				// but the sanitizer removes the block so secrets are not stored
				// in the profile.
				authUserPass = true
				md.NeedsPassword = true
			}
			continue
		case entryLine:
			args := entry.args
			if len(args) == 0 {
				continue
			}
			name := args[0]
			value := ""
			if len(args) > 1 {
				value = args[1]
			}
			switch name {
			case "config":
				return res, fmt.Errorf("this profile includes another file (config %s); import a self-contained .ovpn profile", value)
			case "plugin":
				return res, fmt.Errorf("this profile uses an OpenVPN plugin, which the desktop client does not run")
			case "server", "tls-server":
				return res, fmt.Errorf("this is an OpenVPN server profile, not a client profile")
			case "mode":
				if strings.EqualFold(strings.TrimSpace(value), "server") {
					return res, fmt.Errorf("this is an OpenVPN server profile (mode server), not a client profile")
				}
			case "dev":
				res.Dev = value
				if strings.HasPrefix(strings.ToLower(value), "tap") {
					return res, fmt.Errorf("this profile uses a TAP device, but the desktop client only supports TUN profiles")
				}
				if strings.EqualFold(value, "null") {
					return res, fmt.Errorf("this profile uses dev null, not a real tunnel")
				}
			case "dev-type":
				if strings.HasPrefix(strings.ToLower(value), "tap") {
					return res, fmt.Errorf("this profile uses dev-type tap, but the desktop client only supports TUN profiles")
				}
			case "remote":
				if len(args) < 2 {
					continue
				}
				if !hasRemote {
					md.ServerHost = args[1]
					md.ServerPort = "1194"
					if len(args) >= 3 {
						if _, err := strconv.Atoi(args[2]); err == nil {
							md.ServerPort = args[2]
						}
					}
					if len(args) >= 4 {
						proto = strings.ToLower(args[3])
					}
					hasRemote = true
				}
			case "proto":
				if len(args) > 1 {
					proto = strings.ToLower(args[1])
				}
			case "auth-user-pass":
				authUserPass = true
				md.NeedsPassword = true
			case "http-proxy":
				if len(args) > 3 {
					return res, fmt.Errorf("proxy authentication is not supported")
				}
			case "socks-proxy":
				if len(args) > 3 {
					return res, fmt.Errorf("proxy authentication is not supported")
				}
			case "static-challenge":
				authUserPass = true
				md.NeedsPassword = true
				if len(args) > 1 && strings.TrimSpace(args[1]) != "" {
					md.StaticChallenge = args[1]
				} else {
					md.StaticChallenge = "Static challenge"
				}
			case "askpass":
				askpass = true
				md.PrivateKeyNeed = true
			case "client-cert-not-required":
				md.ClientCertOff = true
			case "setenv":
				if len(args) >= 3 && strings.EqualFold(args[1], "CLIENT_CERT") && strings.TrimSpace(args[2]) == "0" {
					md.ClientCertOff = true
				}
			case "route-nopull":
				res.Warnings = append(res.Warnings,
					"this profile includes route-nopull, so routes and redirect-gateway pushed by the server are ignored; only routes listed in the profile use the tunnel")
			case "tls-client":
				// presence is enough; OpenVPN needs one of client/tls-client.
			}
			if scriptDirectives[name] {
				res.Warnings = append(res.Warnings,
					fmt.Sprintf("removed the profile's %q script directive; the desktop client manages DNS and routes itself", name))
			}
			if name == "pull-filter" && !isAllowedPullFilter(args) {
				res.Warnings = append(res.Warnings, "removed a profile pull-filter so the client's security policy cannot be overridden")
			}
			if refDirectives[name] && len(args) > 1 {
				res.ExternalRefs = append(res.ExternalRefs, args[1])
			}
		}
	}

	if !hasRemote {
		return res, fmt.Errorf("this profile has no remote server address")
	}
	md.ServerHost = strings.TrimSpace(md.ServerHost)
	md.Protocol = proto
	if md.ServerPort == "" {
		md.ServerPort = "1194"
	}
	md.HasCA = inline["ca"] || hasDirective(config, "ca")
	md.HasClientCert = inline["cert"] || hasDirective(config, "cert")
	md.HasClientKey = inline["key"] || hasDirective(config, "key")
	md.HasTLSKey = inline["tls-auth"] || inline["tls-crypt"] || inline["tls-crypt-v2"] ||
		hasDirective(config, "tls-auth", "tls-crypt", "tls-crypt-v2")
	md.ExternalPKI = !md.HasClientCert && !md.HasClientKey && !authUserPass
	md.Autologin = md.HasClientCert && md.HasClientKey && !authUserPass && md.StaticChallenge == ""
	_ = askpass
	return res, nil
}

// ValidateVerifyX509Name rejects an empty or malformed verify-x509-name option;
// OpenVPN requires a non-empty name/prefix.
func ValidateVerifyX509Name(config string) error {
	entries, _, err := scanConfig(config)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.kind != entryLine || len(entry.args) == 0 {
			continue
		}
		if entry.args[0] == "verify-x509-name" && !validVerifyX509NameArgs(entry.args) {
			return fmt.Errorf("this profile has an empty or invalid verify-x509-name option; a non-empty server name or prefix is required")
		}
	}
	return nil
}

func firstQuoted(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, `"`) {
		if end := strings.Index(s[1:], `"`); end >= 0 {
			return s[1 : 1+end]
		}
	}
	parts := fields(s)
	if len(parts) > 0 {
		return strings.Trim(parts[0], `"`)
	}
	return ""
}
