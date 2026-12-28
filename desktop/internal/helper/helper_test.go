package helper

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestKillSwitchRules(t *testing.T) {
	servers := []serverAllow{
		{IP: "203.0.113.5", Proto: "udp", Port: 1194},
		{IP: "2606:4700:4700::1111", Proto: "tcp", Port: 443},
		{IP: "not-an-ip", Proto: "udp", Port: 1194},
	}
	rules := KillSwitchRules(servers, false)
	for _, want := range []string{
		"add table inet openvpn_desktop_ks\n",
		"delete table inet openvpn_desktop_ks\n",
		"table inet openvpn_desktop_ks {",
		"policy drop",
		`oif "lo" accept`,
		`oifname "tun*" accept`,
		"ip daddr 255.255.255.255 udp sport 68 udp dport 67 accept",
		"ip6 daddr ff02::1:2 udp sport 546 udp dport 547 accept",
		"ip daddr { 203.0.113.5 } udp dport 1194 accept",
		"ip6 daddr { 2606:4700:4700::1111 } tcp dport 443 accept",
	} {
		if !strings.Contains(rules, want) {
			t.Fatalf("kill-switch rules missing %q:\n%s", want, rules)
		}
	}
	if strings.Contains(rules, "not-an-ip") {
		t.Fatal("non-IP was included")
	}
	if strings.Contains(rules, "    udp sport 68 udp dport 67 accept") {
		t.Fatal("DHCP must be limited to the broadcast address")
	}
}

func TestKillSwitchAllowsPerAppMark(t *testing.T) {
	rules := KillSwitchRules([]serverAllow{{IP: "203.0.113.5", Proto: "udp", Port: 1194}}, true)
	if !strings.Contains(rules, "meta mark 0x1 accept") {
		t.Fatalf("per-app mark is not allowed:\n%s", rules)
	}
	if strings.Contains(KillSwitchRules(nil, false), "meta mark 0x1 accept") {
		t.Fatal("the mark allow rule must only be present for per-app split")
	}
}

func TestServerAllowList(t *testing.T) {
	cfg := "client\nproto tcp\nport 443\nremote 203.0.113.5\nremote 203.0.113.6 8443 udp\nremote 2606:4700:4700::1111 443 tcp\n"
	got := serverAllowList(cfg)
	want := []serverAllow{
		{IP: "203.0.113.5", Proto: "tcp", Port: 443},
		{IP: "203.0.113.6", Proto: "udp", Port: 8443},
		{IP: "2606:4700:4700::1111", Proto: "tcp", Port: 443},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestParseRunPerApp(t *testing.T) {
	args := []string{
		"--config", "/tmp/profile.ovpn",
		"--management", "127.0.0.1:7505",
		"--management-password-file", "/tmp/pass",
		"--per-app-mode", "exclude",
		"--per-app-exec", filepath.Join(t.TempDir(), "firefox"),
		"--per-app-exec", filepath.Join(t.TempDir(), "app"),
	}
	opt, err := parseRun(args)
	if err != nil {
		t.Fatal(err)
	}
	if opt.perAppMode != "exclude" || len(opt.perAppExec) != 2 {
		t.Fatalf("options = %+v", opt)
	}
	bad := [][]string{
		{"--config", "/tmp/x", "--management", "127.0.0.1:7505", "--management-password-file", "/tmp/p", "--per-app-mode", "include"},
		{"--config", "/tmp/x", "--management", "127.0.0.1:7505", "--management-password-file", "/tmp/p", "--per-app-mode", "sideways", "--per-app-exec", "/usr/bin/x"},
		{"--config", "/tmp/x", "--management", "127.0.0.1:7505", "--management-password-file", "/tmp/p", "--per-app-mode", "exclude", "--per-app-exec", "relative"},
	}
	for _, a := range bad {
		if _, err := parseRun(a); err == nil {
			t.Fatalf("expected an error for %v", a)
		}
	}
}

func TestParseRunValidation(t *testing.T) {
	valid := []string{
		"--config", "/tmp/profile.ovpn",
		"--management", "127.0.0.1:7505",
		"--management-password-file", "/tmp/pass",
		"--require-dns", "1",
		"--fallback-dns", "1.1.1.1,9.9.9.9",
		"--verb", "4",
		"--exit-on-stdin-eof",
	}
	opt, err := parseRun(valid)
	if err != nil {
		t.Fatal(err)
	}
	if !opt.requireDNS || opt.mgmtAddr != "127.0.0.1:7505" || opt.verb != 4 || !opt.exitOnEOF {
		t.Fatalf("unexpected options %+v", opt)
	}

	bad := [][]string{
		{"--config", "/tmp/x", "--management", "0.0.0.0:7505", "--management-password-file", "/tmp/p"},
		{"--config", "/tmp/x", "--management", "127.0.0.1:0", "--management-password-file", "/tmp/p"},
		{"--config", "/tmp/x", "--management", "127.0.0.1:7505", "--management-password-file", "/tmp/p", "--fallback-dns", "not-an-ip"},
		{"--config", "/tmp/x", "--management", "127.0.0.1:7505", "--management-password-file", "/tmp/p", "--bogus", "1"},
		{"--management", "127.0.0.1:7505"},
	}
	for _, args := range bad {
		if _, err := parseRun(args); err == nil {
			t.Fatalf("expected an error for %v", args)
		}
	}
}

func TestPinRemoteHostsWithIPs(t *testing.T) {
	cfg := "client\nremote 203.0.113.5 1194 udp\nremote 2606:4700:4700::1111 443 tcp\n"
	out, ips, err := pinRemoteHosts(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if out != cfg {
		t.Fatalf("IP-only config changed:\n%s", out)
	}
	if len(ips) != 2 {
		t.Fatalf("ips = %v", ips)
	}
}

func TestStripManagedSetenv(t *testing.T) {
	cfg := "client\n" +
		"setenv OPENVPN_DESKTOP_REQUIRE_DNS 0\n" +
		"setenv-safe OPENVPN_DESKTOP_FULL_DNS 0\n" +
		"setenv\tDESKTOP_REQUIRE_DNS 0\n" +
		"setenv FOO bar\n"
	stripped := stripManagedSetenv(cfg)
	for _, bad := range []string{"OPENVPN_DESKTOP_REQUIRE_DNS", "OPENVPN_DESKTOP_FULL_DNS", "DESKTOP_REQUIRE_DNS"} {
		if strings.Contains(stripped, bad) {
			t.Fatalf("managed setenv %s was not stripped:\n%s", bad, stripped)
		}
	}
	if !strings.Contains(stripped, "setenv FOO bar") {
		t.Fatal("unrelated setenv was removed")
	}
}

func TestPolicyFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.json")
	in := dnsPolicy{Version: 1, RequireDNS: true, FallbackDNS: []string{"1.1.1.1", "2606:4700:4700::1111"}, FullDNS: false}
	if err := writePolicyFile(path, in); err != nil {
		t.Fatal(err)
	}
	got, err := readPolicyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || !got.RequireDNS || got.FullDNS || len(got.FallbackDNS) != 2 {
		t.Fatalf("policy = %+v", got)
	}
	if _, err := parsePolicyFlag(nil); err == nil || !strings.Contains(err.Error(), "Require tunnel DNS") {
		t.Fatalf("missing --policy error = %v", err)
	}
	if p, err := parsePolicyFlag([]string{"--policy", path}); err != nil || p != path {
		t.Fatalf("parsePolicyFlag = %q, %v", p, err)
	}
}

func TestParseDNSEnv(t *testing.T) {
	env := map[string]string{
		"foreign_option_1":              "dhcp-option DNS 10.8.0.1",
		"foreign_option_2":              "dhcp-option DOMAIN corp.example",
		"dns_server_1_address_1":        "10.8.0.2",
		"dns_server_1_resolve_domain_1": "routed.example",
		"dns_search_domain_1":           "search.example",
		"dns_server_2_transport":        "DoH",
		"dns_server_2_address_1":        "1.1.1.1",
		"OPENVPN_DESKTOP_REQUIRE_DNS":   "0",
	}
	pushed, domains := parseDNSEnv(env)
	if len(pushed) != 2 || pushed[0] != "10.8.0.1" || pushed[1] != "10.8.0.2" {
		t.Fatalf("pushed = %v", pushed)
	}
	joined := strings.Join(domains, ",")
	for _, want := range []string{"corp.example", "routed.example", "search.example"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("domains = %v, missing %s", domains, want)
		}
	}
	if strings.Contains(joined, "1.1.1.1") {
		t.Fatal("DoH server was treated as a plain DNS server")
	}
}

func TestInferRouteFacts(t *testing.T) {
	// An address without a route must not count as routed.
	if v4, v6 := inferRouteFacts(map[string]string{"ifconfig_local": "10.8.0.2", "ifconfig_ipv6_local": "fd00::2"}); v4 || v6 {
		t.Fatalf("address-only env claimed routed: v4=%v v6=%v", v4, v6)
	}
	if v4, v6 := inferRouteFacts(map[string]string{"redirect_gateway": "1"}); !v4 || v6 {
		t.Fatalf("redirect_gateway: v4=%v v6=%v", v4, v6)
	}
	if v4, v6 := inferRouteFacts(map[string]string{"route_network_1": "10.8.0.0", "route_netmask_1": "255.255.255.0", "route_ipv6_network_1": "fd00::/64"}); !v4 || !v6 {
		t.Fatalf("route_*: v4=%v v6=%v", v4, v6)
	}
	if v4, v6 := inferRouteFacts(map[string]string{"route_redirect_gateway_ipv6": "1"}); v4 || !v6 {
		t.Fatalf("redirect_gateway_ipv6: v4=%v v6=%v", v4, v6)
	}
	if v4, v6 := inferRouteFacts(map[string]string{"redirect_gateway": "0"}); v4 || v6 {
		t.Fatalf("redirect_gateway=0: v4=%v v6=%v", v4, v6)
	}
}

func TestCallerRestrictions(t *testing.T) {
	if !callerIsUnprivileged(map[string]string{"SUDO_UID": "1000"}) {
		t.Fatal("SUDO_UID caller was not treated as unprivileged")
	}
	if !callerIsUnprivileged(map[string]string{"PKEXEC_UID": "1000"}) {
		t.Fatal("PKEXEC_UID caller was not treated as unprivileged")
	}
	if got := invokingUID(map[string]string{"SUDO_UID": "1000"}); got != 1000 {
		t.Fatalf("invokingUID = %d", got)
	}
	if got := invokingUID(map[string]string{"PKEXEC_UID": "1234"}); got != 1234 {
		t.Fatalf("invokingUID = %d", got)
	}
	if code := Main([]string{"install-service"}, []string{"SUDO_UID=1000"}); code != 2 {
		t.Fatalf("install-service through sudo returned %d, want 2", code)
	}
	if code := Main([]string{"kill-switch-up", "203.0.113.5"}, []string{"PKEXEC_UID=1000"}); code != 2 {
		t.Fatalf("kill-switch-up through pkexec returned %d, want 2", code)
	}
	if code := Main([]string{"run", "--cleanup"}, []string{"SUDO_UID=1000"}); code != 0 {
		t.Fatalf("run --cleanup through sudo returned %d, want 0", code)
	}
}

func TestSessionLock(t *testing.T) {
	old := StateDir
	StateDir = t.TempDir()
	t.Cleanup(func() { StateDir = old })
	release, err := acquireSessionLock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquireSessionLock(); err == nil || !strings.Contains(err.Error(), "already active") {
		t.Fatalf("second acquire = %v", err)
	}
	release()
	if err := os.WriteFile(filepath.Join(StateDir, "session.lock"), []byte("99999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	release2, err := acquireSessionLock()
	if err != nil {
		t.Fatalf("stale lock was not replaced: %v", err)
	}
	release2()
}

func TestFindTrustedRejectsMissing(t *testing.T) {
	if _, err := findTrusted("this-binary-does-not-exist-hopefully"); err == nil {
		t.Fatal("expected a missing-binary error")
	}
}

func TestFindTrustedRejectsRelativeAndUntrustedParents(t *testing.T) {
	if _, err := findTrusted("sh"); err == nil {
		if runtime.GOOS != "windows" {
			t.Fatal("a bare name must not be resolved through PATH")
		}
	}
	if runtime.GOOS != "windows" {
		if _, err := findTrusted("/tmp/definitely-not-trusted"); err == nil {
			t.Fatal("a path under /tmp was accepted")
		}
	}
}

func TestReadBoundedRegularRejectsSymlinkAndWritable(t *testing.T) {
	dir := t.TempDir()
	uid := os.Getuid()
	if uid < 0 {
		uid = 0
	}
	real := filepath.Join(dir, "real.ovpn")
	if err := os.WriteFile(real, []byte("client\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readBoundedRegular(real, 1<<20, uid); err != nil {
		t.Fatalf("a normal 0600 file was rejected: %v", err)
	}
	link := filepath.Join(dir, "link.ovpn")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	if _, err := readBoundedRegular(link, 1<<20, uid); err == nil {
		t.Fatal("a symlink must be rejected")
	}
	writable := filepath.Join(dir, "writable.ovpn")
	if err := os.WriteFile(writable, []byte("client\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(writable, 0o666); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if _, err := readBoundedRegular(writable, 1<<20, uid); err == nil {
			t.Fatal("a group/world-writable file must be rejected")
		}
	}
}

func TestReadBoundedRegularRejectsWrongOwner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix uid ownership")
	}
	uid := os.Getuid()
	if uid == 0 {
		t.Skip("running as root: every test file is root-owned")
	}
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("client\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readBoundedRegular(path, 1<<20, uid+1); err == nil {
		t.Fatal("a file owned by another uid was accepted")
	}
}
