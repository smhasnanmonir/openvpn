package helper

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

const ksTable = "openvpn_desktop_ks"

// serverAllow is a VPN server endpoint that the kill switch must keep
// reachable while the tunnel is (re)connecting.
type serverAllow struct {
	IP    string
	Proto string
	Port  int
}

// normalizeProto maps OpenVPN proto values (udp, udp4, udp6, tcp,
// tcp-client, tcp4-client, tcp6-client, tcp-server, ...) to an nftables
// protocol keyword.
func normalizeProto(raw string) string {
	switch {
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "tcp"):
		return "tcp"
	case strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "udp"):
		return "udp"
	}
	return ""
}

// serverAllowList extracts the resolved server endpoints from a pinned
// profile. Global --proto/--port set defaults; a remote line's own port and
// proto override them. OpenVPN <connection> blocks are not handled here
// because the profile allowlist in internal/profile rejects/drops them before
// this runs (allowedInlineTags does not include "connection").
func serverAllowList(config string) []serverAllow {
	lines := strings.Split(config, "\n")
	proto := "udp"
	port := 1194
	for _, line := range lines {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") || strings.HasPrefix(fields[0], ";") {
			continue
		}
		switch strings.ToLower(strings.TrimPrefix(fields[0], "--")) {
		case "proto":
			if len(fields) >= 2 {
				if p := normalizeProto(fields[1]); p != "" {
					proto = p
				}
			}
		case "port":
			if len(fields) >= 2 {
				if n, err := strconv.Atoi(fields[1]); err == nil && n > 0 && n < 65536 {
					port = n
				}
			}
		}
	}
	var out []serverAllow
	for _, line := range lines {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") || strings.HasPrefix(fields[0], ";") {
			continue
		}
		if !strings.EqualFold(strings.TrimPrefix(fields[0], "--"), "remote") {
			continue
		}
		ip := net.ParseIP(fields[1])
		if ip == nil {
			continue
		}
		p, pt := proto, port
		for _, arg := range fields[2:] {
			if n, err := strconv.Atoi(arg); err == nil && n > 0 && n < 65536 {
				pt = n
				continue
			}
			if np := normalizeProto(arg); np != "" {
				p = np
			}
		}
		out = append(out, serverAllow{IP: ip.String(), Proto: p, Port: pt})
	}
	return out
}

// KillSwitchRules returns one atomic nftables transaction for the strict
// output kill switch. Loopback, the tunnel, established flows, DHCP to the
// limited broadcast/multicast address, IPv6 neighbour discovery and only the
// profile's server IPs on the profile's protocol/port are allowed; everything
// else is dropped. `add table; delete table; table …` in one nft -f input
// replaces the table atomically, so there is no unprotected window.
func KillSwitchRules(servers []serverAllow, allowMark bool) string {
	var b strings.Builder
	b.WriteString("add table inet " + ksTable + "\n")
	b.WriteString("delete table inet " + ksTable + "\n")
	b.WriteString("table inet " + ksTable + " {\n")
	b.WriteString("  chain output {\n")
	b.WriteString("    type filter hook output priority 0; policy drop;\n")
	b.WriteString("    oif \"lo\" accept\n")
	b.WriteString("    oifname \"tun*\" accept\n")
	b.WriteString("    oifname \"tap*\" accept\n")
	if allowMark {
		// Per-app split tunneling intentionally lets selected apps use the
		// physical path. Only CAP_NET_ADMIN processes can set SO_MARK/0x1.
		b.WriteString("    meta mark 0x1 accept\n")
	}
	b.WriteString("    ct state established,related accept\n")
	// Keep DHCP working without opening the firewall to arbitrary addresses:
	// only the limited broadcast address (IPv4) and the DHCPv6 server
	// multicast group are allowed.
	b.WriteString("    ip daddr 255.255.255.255 udp sport 68 udp dport 67 accept\n")
	b.WriteString("    ip6 daddr ff02::1:2 udp sport 546 udp dport 547 accept\n")
	b.WriteString("    icmpv6 type { nd-router-solicit, nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert, destination-unreachable, packet-too-big, time-exceeded, parameter-problem } accept\n")

	type group struct {
		proto string
		port  int
		v4    []string
		v6    []string
	}
	groups := map[string]*group{}
	for _, s := range servers {
		parsed := net.ParseIP(strings.TrimSpace(s.IP))
		if parsed == nil {
			continue
		}
		proto := normalizeProto(s.Proto)
		if proto == "" {
			proto = "udp"
		}
		port := s.Port
		if port <= 0 || port > 65535 {
			port = 1194
		}
		key := fmt.Sprintf("%s/%d", proto, port)
		g := groups[key]
		if g == nil {
			g = &group{proto: proto, port: port}
			groups[key] = g
		}
		if parsed.To4() != nil {
			g.v4 = append(g.v4, parsed.To4().String())
		} else {
			g.v6 = append(g.v6, parsed.String())
		}
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		g := groups[k]
		if len(g.v4) > 0 {
			fmt.Fprintf(&b, "    ip daddr { %s } %s dport %d accept\n", strings.Join(uniqueSorted(g.v4), ", "), g.proto, g.port)
		}
		if len(g.v6) > 0 {
			fmt.Fprintf(&b, "    ip6 daddr { %s } %s dport %d accept\n", strings.Join(uniqueSorted(g.v6), ", "), g.proto, g.port)
		}
	}
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}

func uniqueSorted(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// InstallKillSwitch atomically replaces the kill-switch table in one nft
// transaction. allowMark lets per-app bypass traffic through when that
// feature is active. The table stays installed across session retries and is
// removed by RemoveKillSwitch (kill-switch-down / cleanup) on final stop.
func InstallKillSwitch(servers []serverAllow, allowMark bool) error {
	nft, err := findTrusted("nft")
	if err != nil {
		return err
	}
	return runTrustedStdin(KillSwitchRules(servers, allowMark), nft, "-f", "-")
}

// RemoveKillSwitch deletes the table if it exists.
func RemoveKillSwitch() error {
	nft, err := findTrusted("nft")
	if err != nil {
		return err
	}
	return runTrusted(nft, "delete", "table", "inet", ksTable)
}

// KillSwitchActive reports whether the table exists (used by the GUI's
// startup recovery and diagnostics).
func KillSwitchActive() bool {
	nft, err := findTrusted("nft")
	if err != nil {
		return false
	}
	return runTrusted(nft, "list", "table", "inet", ksTable) == nil
}
