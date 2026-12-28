package profile

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
)

func pemBlock(label, payload string) string {
	return "-----BEGIN " + label + "-----\n" +
		base64.StdEncoding.EncodeToString([]byte(payload)) + "\n" +
		"-----END " + label + "-----"
}

func caBlock(payload string) string {
	return "<ca>\n" + pemBlock("CERTIFICATE", payload) + "\n</ca>"
}

func baseProfile() string {
	return `client
dev tun
proto udp
remote vpn.example.com 1194
auth-user-pass
` + caBlock("ca-one") + `
`
}

func TestWithServerCertificateUsage(t *testing.T) {
	got := WithServerCertificateUsage(baseProfile())
	if !strings.Contains(got, "remote-cert-tls server") {
		t.Fatalf("expected remote-cert-tls server appended, got:\n%s", got)
	}
	// Idempotent.
	if again := WithServerCertificateUsage(got); again != got {
		t.Fatal("transform is not idempotent")
	}
	explicit := baseProfile() + "remote-cert-tls client\nremote-cert-ku 80\nremote-cert-eku clientAuth\n"
	out := WithServerCertificateUsage(explicit)
	if strings.Contains(out, "remote-cert-tls client") || strings.Contains(out, "remote-cert-ku") ||
		strings.Contains(out, "remote-cert-eku") {
		t.Fatalf("profile-supplied certificate constraints survived:\n%s", out)
	}
	if strings.Count(out, "remote-cert-tls server") != 1 {
		t.Fatalf("expected exactly one remote-cert-tls server:\n%s", out)
	}
	withName := baseProfile() + "verify-x509-name vpn.example name\n"
	out = WithServerCertificateUsage(withName)
	if !strings.Contains(out, "verify-x509-name vpn.example name") || !strings.Contains(out, "remote-cert-tls server") {
		t.Fatalf("a non-empty verify-x509-name must be kept:\n%s", out)
	}
	pinned := baseProfile() + "<peer-fingerprint>\nAA:BB\n</peer-fingerprint>\n"
	out = WithServerCertificateUsage(pinned)
	if !strings.Contains(out, "remote-cert-tls server") {
		t.Fatalf("peer-fingerprint profile did not get remote-cert-tls server:\n%s", out)
	}
	if again := WithServerCertificateUsage(out); again != out {
		t.Fatal("transform is not idempotent")
	}
}

func TestTrustPolicy(t *testing.T) {
	if d := ValidateTrust(baseProfile()); !d.Allowed {
		t.Fatalf("CA profile rejected: %s", d.Message)
	}
	noCA := "client\ndev tun\nremote vpn.example.com 1194\nauth-user-pass\n"
	if d := ValidateTrust(noCA); d.Allowed || !strings.Contains(d.Message, "no CA") {
		t.Fatalf("expected rejection without CA, got %+v", d)
	}
	fpOnly := "client\ndev tun\nremote vpn.example.com 1194\nauth-user-pass\n<peer-fingerprint>\nAA:BB\n</peer-fingerprint>\n"
	if d := ValidateTrust(fpOnly); d.Allowed || !strings.Contains(d.Message, "peer-fingerprint") {
		t.Fatalf("expected fingerprint-only rejection, got %+v", d)
	}
	tlsRemote := "client\ndev tun\nremote vpn.example.com 1194\nauth-user-pass\ntls-remote vpn.example.com\n"
	if d := ValidateTrust(tlsRemote); d.Allowed || !strings.Contains(d.Message, "tls-remote") {
		t.Fatalf("tls-remote-only profile must be rejected with a clear message, got %+v", d)
	}
	if d := ValidateTrust("client\ndev tun\nremote vpn.example.com 1194\n<CA>\nAA\n</CA>\n"); d.Allowed {
		t.Fatal("inline tags must be matched case-sensitively; <CA> is not a CA")
	}
	if !HasIgnoredPeerFingerprint(baseProfile() + "<peer-fingerprint>\nAA\n</peer-fingerprint>\n") {
		t.Fatal("expected peer-fingerprint to be detected")
	}
}

func TestCAFingerprintStableAndSensitive(t *testing.T) {
	a := baseProfile()
	b := baseProfile()
	if CAFingerprint(a) == "" {
		t.Fatal("expected a CA fingerprint")
	}
	if CAFingerprint(a) != CAFingerprint(b) {
		t.Fatal("same CA must produce the same fingerprint")
	}
	other := strings.ReplaceAll(baseProfile(), base64.StdEncoding.EncodeToString([]byte("ca-one")),
		base64.StdEncoding.EncodeToString([]byte("ca-two")))
	if CAFingerprint(other) == CAFingerprint(a) {
		t.Fatal("a different CA must change the fingerprint")
	}
	noCA := "client\ndev tun\nremote x 1194\n"
	if CAFingerprint(noCA) != "" {
		t.Fatal("no inline CA must produce no fingerprint")
	}
}

func TestLegacyCipherFindings(t *testing.T) {
	cfg := "cipher AES-256-CBC\ndata-ciphers AES-256-GCM:BF-CBC\n# cipher AES-128-CBC\n"
	findings := LegacyCipherFindings(cfg)
	if len(findings) != 2 {
		t.Fatalf("expected 2 findings, got %+v", findings)
	}
	if LegacyCipherFindings("data-ciphers AES-256-GCM:CHACHA20-POLY1305\n") != nil {
		t.Fatal("AEAD-only profile must have no findings")
	}
}

func TestAEADOnlyPolicy(t *testing.T) {
	cfg := "client\ndev tun\nremote x 1194\nauth-user-pass\ndata-ciphers AES-256-CBC:AES-256-GCM\n" + caBlock("ca") + "\n"
	if err := ValidateAEADOnly(cfg); err == nil || !strings.Contains(err.Error(), "AES-256-CBC") {
		t.Fatalf("expected AEAD-only validation error, got %v", err)
	}
	clean := WithAEADOnlyPushPolicy("client\ndev tun\nremote x 1194\n" + caBlock("ca") + "\n")
	if !strings.Contains(clean, `pull-filter reject "cipher"`) {
		t.Fatalf("missing cipher reject filter:\n%s", clean)
	}
	if !strings.Contains(clean, "data-ciphers AES-256-GCM") {
		t.Fatalf("missing AEAD data-ciphers:\n%s", clean)
	}
	if again := WithAEADOnlyPushPolicy(clean); again != clean {
		t.Fatal("AEAD transform is not idempotent")
	}
}

func TestStrictCompressionPolicy(t *testing.T) {
	cfg := "client\ncompress lz4\ncomp-lzo yes\npull-filter accept \"compress lz4\"\n" + caBlock("ca") + "\n"
	out := WithStrictCompressionPolicy(cfg)
	if strings.Contains(out, "\ncompress lz4") || strings.Contains(out, "\ncomp-lzo yes") {
		t.Fatalf("local compression directives were not removed:\n%s", out)
	}
	if !strings.Contains(out, "allow-compression no") || !strings.Contains(out, `pull-filter reject "compress"`) {
		t.Fatalf("strict policy lines missing:\n%s", out)
	}
	if again := WithStrictCompressionPolicy(out); again != out {
		t.Fatal("strict compression transform is not idempotent")
	}
}

func TestMTUOverrideIsIdempotent(t *testing.T) {
	cfg := "client\ndev tun\n"
	out := WithTunMtuOverride(cfg, 1400)
	if !strings.Contains(out, "tun-mtu 1400") || !strings.Contains(out, "pull-filter ignore tun-mtu") {
		t.Fatalf("MTU override missing:\n%s", out)
	}
	if again := WithTunMtuOverride(out, 1400); again != out {
		t.Fatal("MTU transform is not idempotent")
	}
}

func TestSanitizeConfigRemovesDangerousDirectives(t *testing.T) {
	cfg := `client
dev tun
remote vpn.example.com 1194
up /tmp/evil.sh
down /tmp/evil-down.sh
script-security 3
plugin /tmp/evil.so
config /tmp/evil.conf
management 0.0.0.0 7505
pull-filter accept "cipher AES-256-CBC"
setenv opt block-outside-dns
setenv CLIENT_CERT 0
` + caBlock("ca") + "\n"
	out, removed := SanitizeConfig(cfg)
	for _, banned := range []string{"up /tmp", "down /tmp", "plugin", "config /tmp", "management", "pull-filter", "setenv opt"} {
		if strings.Contains(out, banned) {
			t.Fatalf("dangerous directive %q survived:\n%s", banned, out)
		}
	}
	if !strings.Contains(out, "setenv CLIENT_CERT 0") {
		t.Fatal("a harmless setenv was removed")
	}
	if len(removed) == 0 {
		t.Fatal("expected removed directive names")
	}
}

func TestInlineExternalFiles(t *testing.T) {
	cfg := "client\ndev tun\nremote x 1194\nca ca.crt\ncert client.crt\nkey client.key\nauth-user-pass creds.txt\n"
	files := map[string][]byte{
		"ca.crt":     []byte(pemBlock("CERTIFICATE", "ca")),
		"client.crt": []byte(pemBlock("CERTIFICATE", "cert")),
		"client.key": []byte(pemBlock("PRIVATE KEY", "key")),
	}
	out, warnings, err := InlineExternalFiles(cfg, files)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<ca>") || !strings.Contains(out, "<cert>") || !strings.Contains(out, "<key>") {
		t.Fatalf("inline blocks missing:\n%s", out)
	}
	if strings.Contains(out, "creds.txt") {
		t.Fatal("auth-user-pass file reference should be removed")
	}
	if !strings.Contains(out, "\nauth-user-pass\n") && !strings.HasPrefix(out, "auth-user-pass\n") {
		t.Fatalf("the bare auth-user-pass directive must be kept for Parse:\n%s", out)
	}
	if len(warnings) == 0 {
		t.Fatal("expected inlining warnings")
	}
	if _, _, err := InlineExternalFiles(cfg, map[string][]byte{}); err == nil {
		t.Fatal("missing companion file must fail")
	}
}

func TestInlineExternalFilesPreservesAuthFlags(t *testing.T) {
	cfg := "client\ndev tun\nremote x 1194\nca ca.crt\nauth-user-pass creds.txt\naskpass key.pass\n"
	files := map[string][]byte{"ca.crt": []byte(pemBlock("CERTIFICATE", "ca"))}
	out, _, err := InlineExternalFiles(cfg, files)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Parse(out, "p.ovpn")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Metadata.NeedsPassword || !res.Metadata.PrivateKeyNeed {
		t.Fatalf("flags lost: %+v", res.Metadata)
	}
	if strings.Contains(out, "creds.txt") || strings.Contains(out, "key.pass") {
		t.Fatalf("file references survived:\n%s", out)
	}
}

func TestInlineExternalFilesTLSKeyArguments(t *testing.T) {
	files := map[string][]byte{
		"ta.key":  []byte(pemBlock("OpenVPN Static key V1", "ta")),
		"tc2.key": []byte(pemBlock("OpenVPN Static key V1", "tc2")),
	}
	out, _, err := InlineExternalFiles("client\ntls-auth ta.key 1\ntls-crypt-v2 tc2.key force-cookie\n", files)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<tls-auth>") || !strings.Contains(out, "key-direction 1") {
		t.Fatalf("tls-auth direction lost:\n%s", out)
	}
	if !strings.Contains(out, "<tls-crypt-v2>") || strings.Contains(out, "tls-crypt-v2 tc2.key") {
		t.Fatalf("tls-crypt-v2 was not inlined from its first token:\n%s", out)
	}
}

func TestValidateNoExternalFiles(t *testing.T) {
	if err := ValidateNoExternalFiles("client\nca /etc/ssl/ca.crt\n"); err == nil {
		t.Fatal("expected an external file error")
	}
	if err := ValidateNoExternalFiles("client\n" + caBlock("ca") + "\n"); err != nil {
		t.Fatalf("inline CA rejected: %v", err)
	}
}

func TestParseMetadata(t *testing.T) {
	cfg := `client
dev tun
proto tcp-client
remote vpn.example.com 443 tcp
auth-user-pass
static-challenge "Enter token" 1
` + caBlock("ca") + "\n<cert>\n" + pemBlock("CERTIFICATE", "cert") + "\n</cert>\n<key>\n" + pemBlock("PRIVATE KEY", "key") + "\n</key>\n"
	res, err := Parse(cfg, "Provider.ovpn")
	if err != nil {
		t.Fatal(err)
	}
	md := res.Metadata
	if md.ServerHost != "vpn.example.com" || md.ServerPort != "443" {
		t.Fatalf("unexpected server %+v", md)
	}
	if md.Protocol != "tcp" {
		t.Fatalf("protocol = %q", md.Protocol)
	}
	if !md.NeedsPassword || md.StaticChallenge != "Enter token" {
		t.Fatalf("unexpected auth metadata %+v", md)
	}
	if !md.HasCA || !md.HasClientCert || !md.HasClientKey {
		t.Fatalf("inline material not detected %+v", md)
	}
	if md.Autologin {
		t.Fatal("a user/password profile is not autologin")
	}
	if _, err := Parse("client\ndev tap\nremote x 1194\n", "tap.ovpn"); err == nil {
		t.Fatal("TAP must be rejected")
	}
	if _, err := Parse("client\ndev-type tap\nremote x 1194\n", "tap.ovpn"); err == nil {
		t.Fatal("dev-type tap must be rejected")
	}
	if _, err := Parse("client\ndev tun\nremote x 1194\nverify-x509-name \"\" name\n", "x.ovpn"); err == nil {
		t.Fatal("an empty verify-x509-name must be rejected")
	}
	if _, err := Parse("client\ndev tun\nconfig /tmp/x\n", "x.ovpn"); err == nil {
		t.Fatal("config includes must be rejected")
	}
	if _, err := Parse("client\ndev tun\nplugin /tmp/x.so\nremote x 1194\n", "x.ovpn"); err == nil {
		t.Fatal("plugins must be rejected")
	}
	if _, err := Parse("client\ndev tun\n", "x.ovpn"); err == nil {
		t.Fatal("a profile without remote must be rejected")
	}
	if _, err := Parse("tls-server\nport 1194\ndev tun\n", "server.ovpn"); err == nil {
		t.Fatal("a server profile must be rejected")
	}
	if _, err := Parse("mode server\ntls-server\ndev tun\n", "server.ovpn"); err == nil {
		t.Fatal("a mode server profile must be rejected")
	}
}

func TestBuildAddsClientAndDevDefaults(t *testing.T) {
	cfg := "remote vpn.example.com 1194\nauth-user-pass\n" + caBlock("ca") + "\n"
	out, err := BuildRuntimeConfig(cfg, BuildOptions{Settings: settings.Default()})
	if err != nil {
		t.Fatal(err)
	}
	if !hasDirective(out, "client") || !hasDirective(out, "dev") {
		t.Fatalf("client/dev defaults missing:\n%s", out)
	}
	server := "server 10.8.0.0 255.255.255.0\ndev tun\n" + caBlock("ca") + "\n"
	if _, err := BuildRuntimeConfig(server, BuildOptions{Settings: settings.Default()}); err == nil {
		t.Fatal("a server profile must not build")
	}
}

func TestBuildRuntimeConfig(t *testing.T) {
	cfg := baseProfile() + "up /tmp/evil.sh\n"
	s := settings.Default()
	s.MtuMode = settings.Mtu1400
	s.Cipher = settings.CipherAEADOnly
	out, err := BuildRuntimeConfig(cfg, BuildOptions{Settings: s, FallbackDNS: []string{"1.1.1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"tun-mtu 1400", `pull-filter reject "cipher"`, "data-ciphers AES-256-GCM",
		`pull-filter ignore "setenv-safe"`, "tls-version-min 1.2",
		"auth-nocache", "connect-retry-max 6", "remote-cert-tls server",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in runtime config:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "setenv") && strings.Contains(strings.ToUpper(line), "OPENVPN_DESKTOP_") {
			t.Fatalf("DNS policy must not be passed through setenv: %q", line)
		}
	}
	if strings.Contains(out, "up /tmp/evil.sh") {
		t.Fatal("profile script survived")
	}

	noCA := "client\ndev tun\nremote x 1194\nauth-user-pass\n"
	if _, err := BuildRuntimeConfig(noCA, BuildOptions{Settings: settings.Default()}); err == nil {
		t.Fatal("a profile without a trust anchor must not build")
	}

	cbc := baseProfile() + "data-ciphers AES-256-CBC\n"
	s2 := settings.Default()
	s2.Cipher = settings.CipherAEADOnly
	if _, err := BuildRuntimeConfig(cbc, BuildOptions{Settings: s2}); err == nil {
		t.Fatal("AEAD-only must refuse a CBC profile")
	}
}

func TestSplitTunnelRoutes(t *testing.T) {
	s := settings.Default()
	s.SplitTunnel = settings.SplitExclude
	s.SplitTunnelCIDRs = "10.0.0.0/8, 192.168.1.0/24"
	out, err := BuildRuntimeConfig(baseProfile(), BuildOptions{Settings: s})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "route 10.0.0.0/8 net_gateway") || !strings.Contains(out, "route 192.168.1.0/24 net_gateway") {
		t.Fatalf("exclude routes missing:\n%s", out)
	}

	s.SplitTunnel = settings.SplitInclude
	s.SplitTunnelCIDRs = "203.0.113.0/24"
	out, err = BuildRuntimeConfig(baseProfile(), BuildOptions{Settings: s})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "route 203.0.113.0/24") || !strings.Contains(out, `pull-filter ignore "redirect-gateway"`) {
		t.Fatalf("include routes missing:\n%s", out)
	}
}

func TestPerAppWarnings(t *testing.T) {
	s := settings.Default()
	s.Compression = settings.CompressionStrict
	s.PerAppMode = settings.PerAppExclude
	s.PerAppExecutables = []string{"/usr/bin/firefox"}
	warnings := RuntimeWarnings(s)
	found := false
	for _, w := range warnings {
		if strings.Contains(w, "selected applications bypass the VPN") {
			found = true
		}
	}
	if !found {
		t.Fatalf("per-app warning missing: %v", warnings)
	}
}

func TestRuntimeWarnings(t *testing.T) {
	s := settings.Default()
	if len(RuntimeWarnings(s)) == 0 {
		t.Fatal("the default compatibility compression should be called out")
	}
	s = settings.Default()
	s.Compression = settings.CompressionStrict
	s.SplitTunnel = settings.SplitOff
	s.RequireTunnelDNS = true
	s.KillSwitch = false
	if len(RuntimeWarnings(s)) != 0 {
		t.Fatalf("expected no warnings, got %v", RuntimeWarnings(s))
	}
}

func TestTokenizeLineMatchesOpenVPN(t *testing.T) {
	tests := []struct {
		line string
		want []string
	}{
		{"up /tmp/x", []string{"up", "/tmp/x"}},
		{"--up /tmp/x", []string{"up", "/tmp/x"}},
		{"--up", []string{"up"}},
		{"--", []string{"--"}},
		{`"up" /tmp/x`, []string{"up", "/tmp/x"}},
		{`'up' '/tmp/x'`, []string{"up", "/tmp/x"}},
		{"up\vx", []string{"up", "x"}},
		{"up\fx", []string{"up", "x"}},
		{"up\rx", []string{"up", "x"}},
		{"up\tx", []string{"up", "x"}},
		{"  up   x  ", []string{"up", "x"}},
		{`"foo"bar`, []string{"foo", "bar"}},
		{`foo"bar"`, []string{`foo"bar"`}},
		{`"a\"b"`, []string{`a"b`}},
		{`a\\b`, []string{`a\b`}},
		{`foo\ bar baz`, []string{"foo bar", "baz"}},
		{`'a\b'`, []string{`a\b`}},
		{"foo # comment", []string{"foo"}},
		{"foo#bar", []string{"foo#bar"}},
		{`"a#b" c`, []string{"a#b", "c"}},
		{"# comment", nil},
		{"; comment", nil},
		{`\# not an escape`, nil},
		{`"" x`, []string{"", "x"}},
		{"", nil},
	}
	for _, tc := range tests {
		got, err := TokenizeLine(tc.line)
		if err != nil {
			t.Fatalf("TokenizeLine(%q) error: %v", tc.line, err)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("TokenizeLine(%q) = %q, want %q", tc.line, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("TokenizeLine(%q) = %q, want %q", tc.line, got, tc.want)
			}
		}
	}
	bad := []string{
		`"unterminated`,
		`'unterminated`,
		`foo\`,
		`\`,
		`u\p x`,
		`foo\q`,
		`foo\#bar`,
		"foo\x00bar",
	}
	for _, line := range bad {
		if got, err := TokenizeLine(line); err == nil {
			t.Fatalf("TokenizeLine(%q) accepted as %q", line, got)
		}
	}
}

func FuzzTokenize(f *testing.F) {
	seeds := []string{
		"client", "--up /tmp/x", `"up" x`, `u\p x`, "up\vx", `'a b' c`,
		"foo # comment", "<ca>", "setenv opt\tup x", "a\\\\b", `"a\"b"`,
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		args, err := TokenizeLine(line)
		if err != nil {
			return
		}
		if len(args) > maxConfigParms {
			t.Fatalf("too many tokens for %q: %d", line, len(args))
		}
		for _, arg := range args {
			if strings.ContainsRune(arg, 0) {
				t.Fatalf("token contains NUL for %q: %q", line, args)
			}
		}
	})
}

func TestSanitizeConfigRejectsBypassesAndFiles(t *testing.T) {
	dangerous := []string{
		// D3 tokenizer bypasses.
		`--up /tmp/evil`,
		`"up" /tmp/evil`,
		`'up' /tmp/evil`,
		`u\p /tmp/evil`,
		"up\v/tmp/evil",
		"up\f/tmp/evil",
		"up\r/tmp/evil",
		`--script-security 2`,
		`--config /tmp/evil`,
		`--log /etc/shadow`,
		`--pull-filter accept redirect-gateway`,
		"setenv opt\tup /tmp/evil",
		"setenv opt block-outside-dns",
		`setenv-safe DESKTOP_REQUIRE_DNS 0`,
		`setenv-safe OPENVPN_DESKTOP_REQUIRE_DNS 1`,
		`setenv "DESKTOP_FULL_DNS" 0`,
		`setenv FOO bar`,
		`setenv FORWARD_COMPATIBLE 1`,
		// D4 missing script/plugin hooks.
		`ipchange /tmp/evil`,
		`client-crresponse /tmp/evil`,
		`tls-crypt-v2-verify /tmp/evil`,
		`dns-updown /tmp/evil`,
		`win-sys /tmp/evil`,
		`ignore-unknown-option capath`,
		// D7 file-path options.
		`http-proxy proxy.example 8080 /etc/passwd`,
		`http-proxy proxy.example 8080 auto`,
		`http-proxy proxy.example 8080 stdin`,
		`socks-proxy proxy.example 1080 /etc/passwd`,
		`http-proxy-user-pass /tmp/up`,
		`replay-persist /tmp/replay`,
		`capath /etc/ssl/certs`,
		`pkcs12 /tmp/cert.p12`,
		`extra-certs /tmp/extra.pem`,
		`crl-verify /tmp/crl.pem`,
		`dh /tmp/dh.pem`,
		`secret /tmp/secret.key`,
		`tmp-dir /tmp`,
		`dev-node /dev/net/tun`,
		`auth-gen-token-secret /tmp/token`,
		`ifconfig-pool-persist /tmp/ipp.txt`,
		`route-method /tmp/x`,
		`ip-win32 /tmp/x`,
		`service /tmp/x`,
		`msg-channel /tmp/x`,
		`ca /etc/ssl/ca.crt`,
		`cert client.crt`,
		`key client.key`,
		`tls-auth ta.key`,
		`tls-crypt ta.key`,
		`tls-crypt-v2 key`,
		// D50 / D48 / D84 / D49.
		`route-noexec`,
		`ifconfig-noexec`,
		`tls-remote vpn.example.com`,
		`dev-type tap`,
		`dev tap0`,
		`cipher none`,
		`data-ciphers AES-256-GCM:none`,
		`auth none`,
		`verify-x509-name "" name`,
		"up\t/tmp/evil",
		"up\x00x",
		`up "unterminated`,
	}
	for _, line := range dangerous {
		out, removed := SanitizeConfig("client\ndev tun\nremote x 1194\n" + line + "\n")
		if strings.Contains(out, line) {
			t.Fatalf("line %q survived sanitization:\n%s", line, out)
		}
		if len(removed) == 0 {
			t.Fatalf("line %q was not reported as removed:\n%s", line, out)
		}
	}
	// A malformed line must not make the following directive disappear.
	out, _ := SanitizeConfig("client\ndev tun\nup \"unterminated\nremote x 1194\n")
	if !strings.Contains(out, "remote x 1194") {
		t.Fatalf("valid line after an invalid line was lost:\n%s", out)
	}
}

func TestSanitizeConfigAllowsSafeClientDirectives(t *testing.T) {
	allowed := []string{
		"client", "tls-client", "dev tun", "dev-type tun", "proto udp",
		"remote vpn.example.com 1194", "remote-random", "resolv-retry infinite",
		"nobind", "persist-key", "persist-tun", "key-direction 1",
		"tls-client", "cipher AES-256-GCM", "data-ciphers AES-256-GCM:CHACHA20-POLY1305",
		"data-ciphers-fallback AES-256-GCM", "auth SHA256", "auth-user-pass",
		"auth-nocache", "auth-retry none", "remote-cert-tls server",
		"verify-x509-name vpn.example name", "tls-version-min 1.2",
		"tls-version-max 1.3", "tls-cipher TLS-ECDHE-RSA-WITH-AES-256-GCM-SHA384",
		"tls-ciphersuites TLS_AES_256_GCM_SHA384", "tls-groups X25519",
		"compress lz4", "allow-compression no", "mute 20", "mute-replay-warnings",
		"verb 4", "reneg-sec 3600", "keepalive 10 120", "ping 10", "ping-restart 60",
		"ping-exit 30", "connect-retry 5 60", "connect-retry-max 6",
		"server-poll-timeout 10", "hand-window 60", "float", "fragment 1300",
		"mssfix 1400", "tun-mtu 1400", "sndbuf 0", "rcvbuf 0",
		"explicit-exit-notify 3", "redirect-gateway def1", "route 10.0.0.0 255.0.0.0",
		"route-ipv6 2001:db8::/32", "route-nopull", "block-ipv6", "pull",
		"dhcp-option DNS 10.0.0.1", "block-outside-dns", "register-dns",
		"static-challenge \"Enter token\" 1", "setenv CLIENT_CERT 0",
		"setenv UV_USER 1", "push-peer-info", "peer-fingerprint AA:BB",
		"http-proxy proxy.example 8080", "socks-proxy proxy.example 1080",
		"http-proxy-option VERSION 1.1", "allow-recursive-routing",
		"ifconfig-nowarn", "topology subnet", "inactive 600", "tun-ipv6",
		"allow-pull-fqdn", "machine-readable-output", "askpass",
	}
	for _, line := range allowed {
		out, removed := SanitizeConfig("client\ndev tun\nremote x 1194\n" + line + "\n")
		if !strings.Contains(out, line) {
			t.Fatalf("safe line %q was removed (removed=%v):\n%s", line, removed, out)
		}
	}
	// Inline PKI blocks are kept verbatim; unknown/uppercase tags are removed.
	cfg := "client\ndev tun\nremote x 1194\n<ca>\nPEM-BODY\n</ca>\n<CA>\nBAD\n</CA>\n<auth-user-pass>\nu\np\n</auth-user-pass>\n"
	out, _ := SanitizeConfig(cfg)
	if !strings.Contains(out, "PEM-BODY") {
		t.Fatalf("inline CA was removed:\n%s", out)
	}
	if strings.Contains(out, "BAD") || strings.Contains(out, "auth-user-pass") {
		t.Fatalf("disallowed inline block survived:\n%s", out)
	}
}

func TestBuildTLSVersionFloor(t *testing.T) {
	for _, cfg := range []string{
		"client\ndev tun\nremote x 1194\n" + caBlock("ca") + "\n",
		"client\ndev tun\nremote x 1194\ntls-version-min 1.0\n" + caBlock("ca") + "\n",
		"client\ndev tun\nremote x 1194\ntls-version-min 1.1 or-highest\n" + caBlock("ca") + "\n",
	} {
		out, err := BuildRuntimeConfig(cfg, BuildOptions{Settings: settings.Default()})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "tls-version-min 1.0") || strings.Contains(out, "tls-version-min 1.1") {
			t.Fatalf("weaker TLS version survived:\n%s", out)
		}
		if strings.Count(out, "tls-version-min") != 1 || !strings.Contains(out, "tls-version-min 1.2") {
			t.Fatalf("TLS 1.2 floor missing:\n%s", out)
		}
	}
	for _, version := range []string{"1.2", "1.3"} {
		cfg := "client\ndev tun\nremote x 1194\ntls-version-min " + version + "\n" + caBlock("ca") + "\n"
		out, err := BuildRuntimeConfig(cfg, BuildOptions{Settings: settings.Default()})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(out, "tls-version-min") != 1 || !strings.Contains(out, "tls-version-min "+version) {
			t.Fatalf("profile TLS %s was changed:\n%s", version, out)
		}
	}
}

func TestParseAuthFlagsFromFileDirectives(t *testing.T) {
	cfg := "client\ndev tun\nremote x 1194\n" + caBlock("ca") + "\nauth-user-pass creds.txt\naskpass key.pass\n"
	in, _, err := InlineExternalFiles(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Parse(in, "p.ovpn")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Metadata.NeedsPassword || !res.Metadata.PrivateKeyNeed {
		t.Fatalf("flags = %+v", res.Metadata)
	}
}

func TestParseRouteNopullWarning(t *testing.T) {
	cfg := "client\ndev tun\nremote x 1194\nroute-nopull\n" + caBlock("ca") + "\n"
	res, err := Parse(cfg, "p.ovpn")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "route-nopull") {
			found = true
		}
	}
	if !found {
		t.Fatalf("route-nopull warning missing: %v", res.Warnings)
	}
}

func TestParseInlineAuthUserPassRemovedAndFlagged(t *testing.T) {
	cfg := "client\ndev tun\nremote x 1194\n<auth-user-pass>\nuser\npass\n</auth-user-pass>\n" + caBlock("ca") + "\n"
	res, err := Parse(cfg, "p.ovpn")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Metadata.NeedsPassword {
		t.Fatalf("inline auth-user-pass did not set NeedsPassword: %+v", res.Metadata)
	}
	clean, _ := SanitizeConfig(cfg)
	if strings.Contains(clean, "auth-user-pass") || strings.Contains(clean, "pass") {
		t.Fatalf("inline credentials survived sanitization:\n%s", clean)
	}
	if _, err := BuildRuntimeConfig("client\ndev-type tap\nremote x 1194\n"+caBlock("ca")+"\n",
		BuildOptions{Settings: settings.Default()}); err == nil {
		t.Fatal("BuildRuntimeConfig accepted dev-type tap")
	}
}

func TestParseRejectsDisabledCrypto(t *testing.T) {
	for _, line := range []string{"cipher none", "data-ciphers none", "auth none", "data-ciphers AES-256-GCM:none"} {
		cfg := "client\ndev tun\nremote x 1194\n" + caBlock("ca") + "\n" + line + "\n"
		if _, err := Parse(cfg, "x.ovpn"); err == nil {
			t.Fatalf("Parse accepted %q", line)
		}
		if _, err := BuildRuntimeConfig(cfg, BuildOptions{Settings: settings.Default()}); err == nil {
			t.Fatalf("BuildRuntimeConfig accepted %q", line)
		}
	}
}

func TestLongProfileLinesRejected(t *testing.T) {
	long := strings.Repeat("A", 254)
	configs := []string{
		"client\ndev tun\nremote x 1194\n# " + long + "\n",
		"client\ndev tun\nremote x 1194\n<ca>\n" + long + "\n</ca>\n",
		"client\ndev tun\nremote x 1194\n# " + strings.Repeat("A", 252) + "\r\n",
	}
	for _, cfg := range configs {
		if _, err := Parse(cfg, "long.ovpn"); err == nil {
			t.Fatalf("Parse accepted a long line:\n%s", cfg)
		}
		if _, _, err := InlineExternalFiles(cfg, nil); err == nil {
			t.Fatalf("InlineExternalFiles accepted a long line:\n%s", cfg)
		}
		if err := ValidateNoExternalFiles(cfg); err == nil {
			t.Fatalf("ValidateNoExternalFiles accepted a long line:\n%s", cfg)
		}
		out, removed := SanitizeConfig(cfg)
		if out != "" || len(removed) == 0 {
			t.Fatalf("SanitizeConfig did not reject the whole profile: out=%q removed=%v", out, removed)
		}
		if _, err := BuildRuntimeConfig(cfg, BuildOptions{Settings: settings.Default()}); err == nil {
			t.Fatalf("BuildRuntimeConfig accepted a long line:\n%s", cfg)
		}
	}
	// A 253-byte raw line is allowed; the same line at 254 bytes (including a
	// trailing \r before stripping) is rejected.
	okCfg := "client\ndev tun\nremote x 1194\n" + caBlock("ca") + "\n# " + strings.Repeat("A", 251) + "\n"
	if _, err := Parse(okCfg, "ok.ovpn"); err != nil {
		t.Fatalf("253-byte line rejected: %v", err)
	}
	tooLongCR := "client\ndev tun\nremote x 1194\n" + caBlock("ca") + "\n# " + strings.Repeat("A", 251) + "\r\n"
	if _, err := Parse(tooLongCR, "long.ovpn"); err == nil {
		t.Fatal("254-byte raw line including \\r was accepted")
	}
}

func TestNULRejectedEverywhere(t *testing.T) {
	configs := []string{
		"client\ndev tun\nremote x 1194\n\x00\n",
		"client\ndev tun\nremote x 1194\n<ca>\nPEM\x00BODY\n</ca>\n",
	}
	for _, cfg := range configs {
		if _, err := Parse(cfg, "nul.ovpn"); err == nil {
			t.Fatal("Parse accepted NUL")
		}
		if _, _, err := InlineExternalFiles(cfg, nil); err == nil {
			t.Fatal("InlineExternalFiles accepted NUL")
		}
		if err := ValidateNoExternalFiles(cfg); err == nil {
			t.Fatal("ValidateNoExternalFiles accepted NUL")
		}
		out, removed := SanitizeConfig(cfg)
		if out != "" || len(removed) == 0 {
			t.Fatalf("SanitizeConfig did not reject NUL: out=%q removed=%v", out, removed)
		}
	}
	if inlineCloseMatch("\x00</ca>", "ca") {
		t.Fatal("NUL was treated as leading whitespace before a close tag")
	}
	if !inlineCloseMatch(" \t</ca> trailing", "ca") {
		t.Fatal("valid close tag with trailing text was not matched")
	}
}

func TestTokenizeArgumentCap(t *testing.T) {
	fifteen := strings.TrimSpace(strings.Repeat("a ", 15))
	if args, err := TokenizeLine(fifteen); err != nil || len(args) != 15 {
		t.Fatalf("15 tokens rejected: args=%d err=%v", len(args), err)
	}
	sixteen := strings.TrimSpace(strings.Repeat("a ", 16))
	if args, err := TokenizeLine(sixteen); err == nil {
		t.Fatalf("16 tokens accepted as %q", args)
	}
}

func TestCaseSensitiveDirectiveNames(t *testing.T) {
	cfg := "client\ndev tun\nremote x 1194\nROUTE 10.0.0.0/8\nSetEnv CLIENT_CERT 0\nCLIENT\n"
	out, removed := SanitizeConfig(cfg)
	for _, bad := range []string{"ROUTE", "SetEnv", "CLIENT"} {
		if strings.Contains(out, bad) {
			t.Fatalf("uppercase directive %q survived:\n%s", bad, out)
		}
		found := false
		for _, r := range removed {
			if r == bad {
				found = true
			}
		}
		if !found {
			t.Fatalf("removed list %v does not report %q", removed, bad)
		}
	}
}

func TestGeneratedPullFiltersSurviveSanitize(t *testing.T) {
	s := settings.Default()
	s.MtuMode = settings.Mtu1400
	s.Cipher = settings.CipherAEADOnly
	s.Compression = settings.CompressionStrict
	s.SplitTunnel = settings.SplitInclude
	s.SplitTunnelCIDRs = "203.0.113.0/24"
	cfg := baseProfile() + "pull-filter accept \"cipher AES-256-CBC\"\npull-filter ignore \"route\"\n"
	out, err := BuildRuntimeConfig(cfg, BuildOptions{Settings: s})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "AES-256-CBC") || strings.Contains(out, `pull-filter ignore "route"`) {
		t.Fatalf("profile-supplied pull-filter survived build:\n%s", out)
	}
	clean, removed := SanitizeConfig(out)
	if len(removed) != 0 {
		t.Fatalf("re-sanitizing the runtime config removed directives: %v", removed)
	}
	want := []string{
		`pull-filter accept "cipher AES-256-GCM"`,
		`pull-filter accept "cipher AES-192-GCM"`,
		`pull-filter accept "cipher AES-128-GCM"`,
		`pull-filter accept "cipher CHACHA20-POLY1305"`,
		`pull-filter reject "cipher"`,
		`pull-filter accept "comp-lzo no"`,
		`pull-filter reject "comp-lzo"`,
		`pull-filter reject "compress"`,
		`pull-filter ignore "redirect-gateway"`,
		`pull-filter ignore "redirect-gateway-ipv6"`,
		`pull-filter ignore tun-mtu`,
		`pull-filter ignore "setenv-safe"`,
	}
	for _, line := range want {
		if !strings.Contains(clean, line) {
			t.Fatalf("generated pull-filter %q was removed by SanitizeConfig:\n%s", line, clean)
		}
	}
	// Every exported fixed entry must itself survive sanitization.
	for _, line := range PullFilterLines {
		if check, _ := SanitizeConfig(line + "\n"); !strings.Contains(check, line) {
			t.Fatalf("PullFilterLines entry %q did not survive sanitization", line)
		}
	}
}

func TestParseRejectsProxyAuthentication(t *testing.T) {
	for _, line := range []string{
		`http-proxy proxy.example 8080 /tmp/auth`,
		`http-proxy proxy.example 8080 auto`,
		`http-proxy proxy.example 8080 auto-nct`,
		`http-proxy proxy.example 8080 stdin`,
		`socks-proxy proxy.example 1080 /tmp/auth`,
	} {
		cfg := "client\ndev tun\nremote x 1194\n" + caBlock("ca") + "\n" + line + "\n"
		_, err := Parse(cfg, "p.ovpn")
		if err == nil || !strings.Contains(err.Error(), "proxy authentication is not supported") {
			t.Fatalf("Parse(%q) error = %v", line, err)
		}
	}
	for _, line := range []string{`http-proxy proxy.example 8080`, `socks-proxy proxy.example 1080`, `socks-proxy proxy.example`} {
		cfg := "client\ndev tun\nremote x 1194\n" + caBlock("ca") + "\n" + line + "\n"
		if _, err := Parse(cfg, "p.ovpn"); err != nil {
			t.Fatalf("Parse(%q) rejected: %v", line, err)
		}
	}
}

func TestRemovedLegacyOptions(t *testing.T) {
	for _, line := range []string{"client-cert-not-required", "auth-user-pass-optional"} {
		out, removed := SanitizeConfig("client\ndev tun\nremote x 1194\n" + line + "\n")
		if strings.Contains(out, line) {
			t.Fatalf("%q survived sanitization:\n%s", line, out)
		}
		found := false
		for _, r := range removed {
			if r == line {
				found = true
			}
		}
		if !found {
			t.Fatalf("%q missing from removed list %v", line, removed)
		}
	}
	// The Parse metadata flags remain accurate even though the directives are
	// removed before the profile is stored.
	res, err := Parse("client\ndev tun\nremote x 1194\n"+caBlock("ca")+
		"\nclient-cert-not-required\nauth-user-pass-optional\n", "p.ovpn")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Metadata.ClientCertOff {
		t.Fatal("client-cert-not-required did not set ClientCertOff")
	}
	if res.Metadata.NeedsPassword {
		t.Fatal("auth-user-pass-optional must not set NeedsPassword")
	}
}

func TestInlineTLSKeyDirectionConflict(t *testing.T) {
	files := map[string][]byte{"ta.key": []byte(pemBlock("OpenVPN Static key V1", "ta"))}
	cfg := "client\ntls-auth ta.key 1\nkey-direction 1\n"
	out, _, err := InlineExternalFiles(cfg, files)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out, "key-direction"); got != 1 {
		t.Fatalf("expected one key-direction, got %d:\n%s", got, out)
	}
	conflict := "client\nkey-direction 0\ntls-auth ta.key 1\n"
	if _, _, err := InlineExternalFiles(conflict, files); err == nil ||
		!strings.Contains(err.Error(), "key-direction") {
		t.Fatalf("conflicting key-direction error = %v", err)
	}
	okNoExisting := "client\ntls-auth ta.key 1\n"
	out, _, err = InlineExternalFiles(okNoExisting, files)
	if err != nil || strings.Count(out, "key-direction 1") != 1 {
		t.Fatalf("missing emitted key-direction: err=%v out=%s", err, out)
	}
}

func TestAllowlistPortFastIO(t *testing.T) {
	cfg := "client\ndev tun\nremote vpn.example.com\nport 443\nrport 8443\nlport 1195\nlport 0\nlport 1024\nfast-io\n"
	clean, removed := SanitizeConfig(cfg)
	for _, want := range []string{"port 443", "rport 8443", "lport 1195", "lport 0", "lport 1024", "fast-io"} {
		if !strings.Contains(clean, want) {
			t.Fatalf("expected %q kept, removed=%v:\n%s", want, removed, clean)
		}
	}
	for _, bad := range []string{"port 0\n", "port 65536\n", "rport abc\n", "lport 1 2\n", "lport 1\n", "lport 80\n", "lport 1023\n", "lport 65536\n", "lport abc\n", "fast-io 1\n"} {
		clean, removed := SanitizeConfig("client\ndev tun\nremote vpn.example.com\n" + bad)
		first := strings.Fields(bad)[0]
		if len(removed) == 0 {
			t.Fatalf("invalid %q was not removed:\n%s", bad, clean)
		}
		if strings.Contains(clean, bad) {
			t.Fatalf("invalid %q survived:\n%s", bad, clean)
		}
		if strings.Contains(clean, first+" 1195") {
			t.Fatalf("unexpected port survived:\n%s", clean)
		}
	}
}

func TestConnectionBlockDropped(t *testing.T) {
	cfg := "client\ndev tun\nremote vpn.example.com\n<connection>\nproto tcp\nport 443\nremote other 8443\n</connection>\n"
	clean, removed := SanitizeConfig(cfg)
	if strings.Contains(clean, "<connection>") || strings.Contains(clean, "proto tcp") || strings.Contains(clean, "8443") {
		t.Fatalf("connection block was not dropped, removed=%v:\n%s", removed, clean)
	}
	found := false
	for _, r := range removed {
		if r == "<connection>" {
			found = true
		}
	}
	if !found {
		t.Fatalf("removed list does not mention <connection>: %v", removed)
	}
}
