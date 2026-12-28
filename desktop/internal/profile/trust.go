package profile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"sort"
	"strings"
)

// TrustMaterial is what a profile gives the client to authenticate the server.
// peer-fingerprint is deliberately excluded: OpenVPN 2.x can enforce it, but
// this client's generated configuration is validated by the same policy as the
// Android/mbedTLS build for parity, so a fingerprint-only profile is rejected
// and a CA certificate is required. HasTLSRemote records the obsolete
// tls-remote option so it can be rejected with a clear message; it is not a
// trust anchor (OpenVPN removed tls-remote in 2.4).
type TrustMaterial struct {
	HasCA              bool
	HasPeerFingerprint bool
	HasTLSRemote       bool
}

// HasServerTrust is true when the client can actually verify the server.
func (m TrustMaterial) HasServerTrust() bool { return m.HasCA }

// TrustDecision is the result of ValidateTrust.
type TrustDecision struct {
	Allowed bool
	Message string
}

const noServerTrustMessage = "This profile has no CA certificate, so the app cannot " +
	"verify that it is really connecting to the intended VPN server. Ask your VPN provider for a " +
	"profile that includes a <ca> certificate, or add one to the .ovpn file, then import it again."

const tlsRemoteRemovedMessage = "This profile relies on tls-remote for server verification, but OpenVPN removed " +
	"tls-remote in version 2.4, so the client cannot enforce it. Ask your VPN provider for a profile " +
	"that includes a <ca> certificate, then import it again."

const peerFingerprintNotEnforcedMessage = "This profile relies only on a peer-fingerprint pin. This client requires a CA certificate " +
	"for parity with the Android client's verified trust model, so a fingerprint-only profile is refused. " +
	"Ask your VPN provider for a profile that includes a <ca> certificate, or add one to the .ovpn file, " +
	"then import it again."

// ScanTrust inspects real (non-comment) lines and inline blocks. Inline tags
// are matched case-sensitively, exactly as OpenVPN matches them.
func ScanTrust(config string) TrustMaterial {
	var m TrustMaterial
	entries, _, err := scanConfig(config)
	if err != nil {
		return m
	}
	for _, entry := range entries {
		switch entry.kind {
		case entryBlock:
			if !entry.closed {
				continue
			}
			switch entry.tag {
			case "ca":
				m.HasCA = true
			case "peer-fingerprint":
				m.HasPeerFingerprint = true
			}
			continue
		case entryLine:
			args := entry.args
			if len(args) == 0 {
				continue
			}
			name := args[0]
			hasValue := len(args) > 1
			switch name {
			case "ca":
				if hasValue && args[1] != "" {
					m.HasCA = true
				}
			case "peer-fingerprint":
				if hasValue && args[1] != "" {
					m.HasPeerFingerprint = true
				}
			case "tls-remote":
				if hasValue && args[1] != "" {
					m.HasTLSRemote = true
				}
			}
		}
	}
	return m
}

// ValidateTrust fails closed for profiles without a trust anchor this client
// can enforce.
func ValidateTrust(config string) TrustDecision {
	m := ScanTrust(config)
	switch {
	case m.HasServerTrust():
		return TrustDecision{Allowed: true}
	case m.HasTLSRemote:
		return TrustDecision{Allowed: false, Message: tlsRemoteRemovedMessage}
	case m.HasPeerFingerprint:
		return TrustDecision{Allowed: false, Message: peerFingerprintNotEnforcedMessage}
	default:
		return TrustDecision{Allowed: false, Message: noServerTrustMessage}
	}
}

// HasIgnoredPeerFingerprint reports a peer-fingerprint pin that is not used as
// the trust anchor (the profile also has a CA, or the caller warns the user).
func HasIgnoredPeerFingerprint(config string) bool {
	return ScanTrust(config).HasPeerFingerprint
}

// CAFingerprint returns a stable SHA-256 over the inline CA certificates, or
// "" when the profile has no extractable inline CA material. It is used to warn
// when a same-named profile is re-imported with a different CA.
func CAFingerprint(config string) string {
	caText, ok := InlineBlock(config, "ca")
	if !ok {
		return ""
	}
	var ders [][]byte
	rest := []byte(caText)
	for {
		block, remaining := pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type == "CERTIFICATE" && len(block.Bytes) > 0 {
			ders = append(ders, block.Bytes)
		}
		rest = remaining
	}
	if len(ders) == 0 {
		// Not parseable as PEM: hash a normalized text form so a text edit is
		// still detected.
		var b strings.Builder
		for _, line := range strings.Split(caText, "\n") {
			l := strings.TrimSpace(line)
			if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, ";") {
				continue
			}
			b.WriteString(l)
			b.WriteByte('\n')
		}
		if b.Len() == 0 {
			return ""
		}
		sum := sha256.Sum256([]byte(b.String()))
		return hex.EncodeToString(sum[:])
	}
	sort.Slice(ders, func(i, j int) bool {
		return hex.EncodeToString(ders[i]) < hex.EncodeToString(ders[j])
	})
	h := sha256.New()
	for _, d := range ders {
		h.Write(d)
	}
	return hex.EncodeToString(h.Sum(nil))
}
