package profile

import "strings"

// ClientCertDisabledDirective is the OpenVPN 2.x equivalent of Core's
// certificate-less user/password mode. For OpenVPN 2.x the profile simply has
// no client certificate; this marker is kept for parity with profiles imported
// by the Android client and is harmless.
const ClientCertDisabledDirective = "setenv CLIENT_CERT 0"

// WithServerCertificateUsage removes any profile-supplied remote-cert-tls,
// remote-cert-ku and remote-cert-eku constraints (including a client constraint
// or an empty list) and always appends `remote-cert-tls server`. A certificate
// signed by the configured CA would otherwise be accepted even if it is a
// client certificate, which is a server-impersonation risk. A non-empty
// verify-x509-name is kept as an additional pin; malformed lines are dropped.
func WithServerCertificateUsage(config string) string {
	cleaned := removeDirectives(config, "remote-cert-tls", "remote-cert-ku", "remote-cert-eku")
	cleaned = removeInvalidVerifyX509NameLines(cleaned)
	return appendLines(cleaned, "remote-cert-tls server")
}

func removeInvalidVerifyX509NameLines(config string) string {
	entries, trailing, err := scanConfig(config)
	if err != nil {
		return ""
	}
	out := make([]string, 0, len(entries))
	changed := false
	for _, entry := range entries {
		if entry.kind == entryLine && len(entry.args) > 0 &&
			entry.args[0] == "verify-x509-name" {
			if !validVerifyX509NameArgs(entry.args) {
				changed = true
				continue
			}
		}
		out = append(out, entry.raw...)
	}
	if !changed {
		return config
	}
	return joinConfig(out, trailing)
}

// WithoutCredentialDirectives removes the bare auth-user-pass and askpass
// directives from a stored profile. The import metadata (NeedsPassword /
// PrivateKeyNeed) records that they were present; at connect time the
// privileged helper receives the credentials from the encrypted vault.
func WithoutCredentialDirectives(config string) string {
	return removeDirectives(config, "auth-user-pass", "askpass")
}

// DeclaresUserPasswordAuth reports a real auth-user-pass directive or inline
// block.
func DeclaresUserPasswordAuth(config string) bool {
	if hasDirective(config, "auth-user-pass") {
		return true
	}
	return hasInlineBlock(config, "auth-user-pass")
}

// DeclaresExternalPki reports an explicit EXTERNAL_PKI request, which this
// client cannot satisfy.
func DeclaresExternalPki(config string) bool {
	entries, _, err := scanConfig(config)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.kind != entryLine || len(e.args) == 0 {
			continue
		}
		name := e.args[0]
		if name == "external_pki" {
			return true
		}
		if name == "setenv" && len(e.args) >= 3 && e.args[1] == "opt" && e.args[2] == "external_pki" {
			return true
		}
	}
	return false
}

// WithoutClientCertificate appends the marker used by profiles that sign in
// with a username/password and have no client certificate.
func WithoutClientCertificate(config string) string {
	entries, _, err := scanConfig(config)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.kind != entryLine || len(e.args) < 3 {
			continue
		}
		if e.args[0] == "setenv" && e.args[1] == "CLIENT_CERT" && e.args[2] == "0" {
			return config
		}
	}
	return appendLines(config, ClientCertDisabledDirective)
}

// NegotiableTLSCiphers removes tls-cipher pins that list only legacy TLS 1.2
// suites (no ECDHE suite). Such a pin makes a TLS 1.3-only provider stall until
// the connection timeout. Pins that still contain an ECDHE suite are kept.
func NegotiableTLSCiphers(config string) string {
	entries, trailing, err := scanConfig(config)
	if err != nil {
		return ""
	}
	out := make([]string, 0, len(entries))
	changed := false
	for _, entry := range entries {
		if entry.kind != entryLine || len(entry.args) < 2 || entry.args[0] != "tls-cipher" {
			out = append(out, entry.raw...)
			continue
		}
		value := strings.Join(entry.args[1:], ":")
		suites := strings.FieldsFunc(value, func(r rune) bool {
			return r == ':' || r == ' ' || r == '\t'
		})
		if len(suites) == 0 {
			out = append(out, entry.raw...)
			continue
		}
		hasECDHE := false
		for _, s := range suites {
			if strings.Contains(strings.ToUpper(s), "ECDHE") {
				hasECDHE = true
				break
			}
		}
		if hasECDHE {
			out = append(out, entry.raw...)
		} else {
			changed = true
		}
	}
	if !changed {
		return config
	}
	return joinConfig(out, trailing)
}

// hasInlineBlock reports whether an exact-case <tag> ... </tag> block is present.
func hasInlineBlock(config, tag string) bool {
	entries, _, err := scanConfig(config)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.kind == entryBlock && e.closed && e.tag == tag {
			return true
		}
	}
	return false
}

// InlineBlock returns the body of the first <tag> block, without the tags.
// Tags are matched case-sensitively as OpenVPN does.
func InlineBlock(config, tag string) (string, bool) {
	entries, _, err := scanConfig(config)
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if e.kind == entryBlock && e.closed && e.tag == tag {
			if len(e.raw) < 2 {
				return "", true
			}
			return strings.Join(e.raw[1:len(e.raw)-1], "\n"), true
		}
	}
	return "", false
}
