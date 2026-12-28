package helper

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/smhasnanmonir/openvpn/desktop/internal/dnspolicy"
)

func dnsMarkerPath(dev string) string {
	return filepath.Join(StateDir, "dns."+sanitizeDev(dev))
}

func sanitizeDev(dev string) string {
	var b strings.Builder
	for _, r := range dev {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "tun"
	}
	return b.String()
}

// These hooks are only allowed from a real root process (getuid()==0): the
// helper run process switches to real uid 0 before starting OpenVPN so its
// re-executed hooks are not treated as unprivileged setuid calls. The
// variables allow unit tests to exercise the refusal path without root.
var (
	dnsHookPrivilegeCheck = func() bool { return os.Getuid() == 0 }
	dnsHookEnsureStateDir = ensureStateDir
	dnsHookKillParent     = killParentProcess
)

// DNSUp is OpenVPN's route-up hook. The policy comes only from the root-owned
// policy file written by `helper run`, never from setenv/OPENVPN_DESKTOP_*
// environment variables. OpenVPN 2.7 discards the route-up script exit code,
// so on any refusal or error this hook also writes a `dns-refused` marker
// next to policy.json and SIGTERMs its parent (the OpenVPN process).
func DNSUp(env map[string]string, policyPath string) error {
	if !dnsHookPrivilegeCheck() {
		return errors.New("dns-up must run as root")
	}
	fail := func(err error) error {
		if err == nil {
			err = errors.New("the fail-closed DNS policy refused the connection")
		}
		writeDNSRefusedMarker(policyPath, err.Error())
		if killErr := dnsHookKillParent(); killErr != nil {
			fmt.Fprintf(os.Stderr, "openvpn-desktop: warning: could not signal the OpenVPN parent: %v\n", killErr)
		}
		return err
	}
	policy, err := readPolicyFile(policyPath)
	if err != nil {
		return fail(err)
	}
	if err := dnsHookEnsureStateDir(); err != nil {
		return fail(err)
	}
	dev := firstNonEmpty(env["dev"], env["tun_dev"], "tun0")
	pushed, domains := parseDNSEnv(env)
	routeV4, routeV6 := inferRouteFacts(env)
	decision := dnspolicy.Decide(pushed, policy.RequireDNS, policy.FallbackDNS, routeV4, routeV6)
	if decision.Refused {
		return fail(errors.New(decision.Reason))
	}
	if len(decision.Servers) == 0 {
		if policy.RequireDNS {
			return fail(errors.New("no usable tunnel DNS resolver was provided and Require tunnel DNS is on"))
		}
		return nil
	}
	if err := applyDNS(dev, decision.Servers, domains, policy.FullDNS); err != nil {
		if policy.RequireDNS {
			return fail(err)
		}
		fmt.Fprintf(os.Stderr, "openvpn-desktop: warning: DNS policy could not be applied: %v\n", err)
		return nil
	}
	_ = os.WriteFile(dnsMarkerPath(dev), []byte(strings.Join(decision.Servers, ",")), 0o644)
	fmt.Printf("[openvpn-desktop] dns=%s fallback=%d\n",
		strings.Join(decision.Servers, ","), boolToInt(decision.UsedFallback))
	return nil
}

// writeDNSRefusedMarker records a policy refusal in the root-owned session
// workDir so `helper run` can turn it into a distinct exit code and a clear
// fatal message for the GUI.
func writeDNSRefusedMarker(policyPath, reason string) {
	if strings.TrimSpace(policyPath) == "" {
		return
	}
	dir := filepath.Dir(policyPath)
	_ = writeFile(filepath.Join(dir, "dns-refused"), []byte(reason+"\n"), 0o600)
}

// parseDNSEnv extracts DNS servers and search domains from OpenVPN's
// foreign_option_N variables (pushed dhcp-option DNS) and from the
// dns_server_N_* / dns_search_domain_N variables exported by the OpenVPN
// 2.6+/2.7 --dns option. OPENVPN_DESKTOP_* variables are ignored.
func parseDNSEnv(env map[string]string) (pushed []string, domains []string) {
	var values []string
	for i := 1; i <= 64; i++ {
		if v := env[fmt.Sprintf("foreign_option_%d", i)]; v != "" {
			values = append(values, v)
		}
	}
	pushed, domains = dnspolicy.ParseForeignOptions(values)
	for i := 1; i <= 64; i++ {
		prefix := fmt.Sprintf("dns_server_%d_", i)
		transport := strings.ToLower(strings.TrimSpace(env[prefix+"transport"]))
		// DoH/DoT resolvers cannot be installed through resolvectl/resolvconf
		// as plain nameservers; do not silently downgrade them to plain DNS.
		if transport != "" && transport != "plain" && transport != "unset" {
			continue
		}
		for j := 1; j <= 16; j++ {
			if addr := strings.TrimSpace(env[fmt.Sprintf("dns_server_%d_address_%d", i, j)]); addr != "" {
				pushed = append(pushed, addr)
			}
		}
		for j := 1; j <= 32; j++ {
			if d := strings.TrimSpace(env[fmt.Sprintf("dns_server_%d_resolve_domain_%d", i, j)]); d != "" {
				domains = append(domains, d)
			}
		}
	}
	for i := 1; i <= 64; i++ {
		if d := strings.TrimSpace(env[fmt.Sprintf("dns_search_domain_%d", i)]); d != "" {
			domains = append(domains, d)
		}
	}
	return pushed, dedupeStrings(domains)
}

// inferRouteFacts derives whether the tunnel actually routes IPv4/IPv6 from
// OpenVPN's route-up environment. An interface address alone (ifconfig_*)
// does NOT count as routed: a tunnel with an address and no route would leak
// DNS queries for that family.
func inferRouteFacts(env map[string]string) (v4, v6 bool) {
	if env["redirect_gateway"] == "1" {
		v4 = true
	}
	switch env["route_redirect_gateway_ipv4"] {
	case "1", "2":
		v4 = true
	}
	switch env["route_redirect_gateway_ipv6"] {
	case "1", "2":
		v6 = true
	}
	for k, v := range env {
		if strings.TrimSpace(v) == "" {
			continue
		}
		if strings.HasPrefix(k, "route_network_") || strings.HasPrefix(k, "route_gateway_") || strings.HasPrefix(k, "route_netmask_") {
			v4 = true
		}
		if strings.HasPrefix(k, "route_ipv6_network_") || strings.HasPrefix(k, "route_ipv6_gateway_") {
			v6 = true
		}
	}
	return v4, v6
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// DNSDown restores the previous resolver configuration.
func DNSDown(env map[string]string) error {
	if !dnsHookPrivilegeCheck() {
		return errors.New("dns-down must run as root")
	}
	dev := firstNonEmpty(env["dev"], env["tun_dev"], "tun0")
	revertDNS(dev)
	_ = restoreResolvBackup()
	_ = os.Remove(dnsMarkerPath(dev))
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
