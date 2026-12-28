package ovpn

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
)

// networkPollInterval is how often the network fingerprint is checked.
// Variables so tests can shorten the watcher cadence and cooldown.
var (
	networkPollInterval   = 3 * time.Second
	networkCooldownPeriod = 30 * time.Second
	networkFingerprintFn  = fingerprintSessionNetwork
)

const networkPersistPolls = 2

// startNetworkWatcher starts the portable interface/sleep watcher (D44/P4).
func (s *Session) startNetworkWatcher() {
	if s.spec.StaticChallenge {
		// SIGUSR1 would replay a cached SCRV1 static-challenge response (P4).
		return
	}
	// Snapshot the watcher configuration on the calling goroutine; the
	// watcher goroutine must not read the package-level knobs that tests
	// temporarily override and restore.
	interval := networkPollInterval
	if interval <= 0 {
		interval = 3 * time.Second
	}
	fingerprint := networkFingerprintFn
	if fingerprint == nil {
		fingerprint = fingerprintSessionNetwork
	}
	cooldown := networkCooldownPeriod
	go s.watchNetwork(interval, fingerprint, cooldown)
}

func (s *Session) watchNetwork(interval time.Duration, fingerprint func(string, []string) string, cooldown time.Duration) {
	tunnel, vpnIPs := s.tunnelInfo()
	tracker := &changeTracker{baseline: fingerprint(tunnel, vpnIPs)}
	lastMono := time.Now()
	lastWall := lastMono.Round(0)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-s.stopped:
			return
		case <-s.ctxDone():
			return
		case now := <-ticker.C:
			tunnel, vpnIPs := s.tunnelInfo()
			current := fingerprint(tunnel, vpnIPs)
			monoDelta := now.Sub(lastMono)
			wallDelta := now.Round(0).Sub(lastWall)
			slept := detectSleepJump(monoDelta, wallDelta, interval)
			lastMono = now
			lastWall = now.Round(0)

			connected, connectedAt, lastSignal := s.watcherState()
			// While disconnected or in the cooldown after a (re)connect keep the
			// baseline current so stale changes cannot fire later (P4).
			if !connected ||
				(!connectedAt.IsZero() && time.Since(connectedAt) < cooldown) ||
				(!lastSignal.IsZero() && time.Since(lastSignal) < cooldown) {
				tracker.reset(current)
				continue
			}
			confirmed := tracker.feed(current)
			if confirmed || slept {
				s.reconnectForNetworkChange(confirmed, slept)
			}
		}
	}
}

// changeTracker requires a new fingerprint to persist across consecutive
// polls before treating it as a real change (P4).
type changeTracker struct {
	baseline  string
	candidate string
	streak    int
}

func (t *changeTracker) reset(fp string) {
	t.baseline = fp
	t.candidate = ""
	t.streak = 0
}

func (t *changeTracker) feed(fp string) bool {
	if fp == t.baseline {
		t.candidate = ""
		t.streak = 0
		return false
	}
	if fp == t.candidate {
		t.streak++
	} else {
		t.candidate = fp
		t.streak = 1
	}
	if t.streak >= networkPersistPolls {
		t.baseline = fp
		t.candidate = ""
		t.streak = 0
		return true
	}
	return false
}

func (s *Session) ctxDone() <-chan struct{} {
	if s.ctx == nil {
		return nil
	}
	return s.ctx.Done()
}

func (s *Session) watcherState() (bool, time.Time, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connected, s.connectedAt, s.lastSignal
}

func (s *Session) tunnelInfo() (string, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tunName, append([]string(nil), s.vpnIPs...)
}

func (s *Session) reconnectForNetworkChange(changed, slept bool) {
	mgmt := s.currentMgmt()
	if mgmt == nil {
		return
	}
	if err := mgmt.Signal("SIGUSR1"); err != nil {
		return
	}
	// P4: mark the session as not connected and start the cooldown so the
	// changed fingerprint after reconnect cannot trigger another SIGUSR1.
	s.mu.Lock()
	s.connected = false
	s.lastSignal = time.Now()
	s.mu.Unlock()
	reason := "Network changed; reconnecting."
	if slept && !changed {
		reason = "System resumed from sleep; reconnecting."
	}
	s.emit(Event{Kind: EventState, State: model.StateReconnecting, Error: reason})
}

// detectSleepJump compares the monotonic and wall-clock elapsed time between
// two ticks. On Windows the monotonic clock may include suspend, so rely on
// the fingerprint there (P4).
func detectSleepJump(monoDelta, wallDelta, interval time.Duration) bool {
	if runtime.GOOS == "windows" {
		return false
	}
	return sleepJumpDetected(monoDelta, wallDelta, interval)
}

// sleepJumpDetected uses a 30s floor so an NTP step of a few seconds does not
// look like a suspend (P4).
func sleepJumpDetected(monoDelta, wallDelta, interval time.Duration) bool {
	threshold := 2 * interval
	if threshold < 30*time.Second {
		threshold = 30 * time.Second
	}
	return wallDelta-monoDelta > threshold
}

type ifaceSnapshot struct {
	Name         string
	Flags        net.Flags
	HardwareAddr string
	Addrs        []string
}

func networkFingerprintInfo() []ifaceSnapshot {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make([]ifaceSnapshot, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, _ := iface.Addrs()
		parts := make([]string, 0, len(addrs))
		for _, a := range addrs {
			parts = append(parts, a.String())
		}
		out = append(out, ifaceSnapshot{
			Name:         iface.Name,
			Flags:        iface.Flags,
			HardwareAddr: iface.HardwareAddr.String(),
			Addrs:        parts,
		})
	}
	return out
}

func fingerprintSessionNetwork(tunnelName string, vpnIPs []string) string {
	return fingerprintSnapshots(networkFingerprintInfo(), tunnelName, vpnIPs)
}

// fingerprintSnapshots hashes only stable up/running non-tunnel interfaces and
// their IPv4 addresses (P4). IPv6 is ignored because portable Go cannot tell
// temporary/privacy addresses apart from stable ones.
func fingerprintSnapshots(ifaces []ifaceSnapshot, tunnelName string, vpnIPs []string) string {
	excludedIPs := make(map[string]bool, len(vpnIPs))
	for _, raw := range vpnIPs {
		if ip := parseAddrIP(raw); ip != nil {
			excludedIPs[ip.String()] = true
		}
	}
	tunnelLower := strings.ToLower(tunnelName)
	entries := make([]string, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		const want = net.FlagUp | net.FlagRunning
		if iface.Flags&want != want {
			continue
		}
		if tunnelName != "" && strings.EqualFold(iface.Name, tunnelName) {
			continue
		}
		lowerName := strings.ToLower(iface.Name)
		if isIgnoredInterfaceName(lowerName, tunnelLower) {
			continue
		}
		parts := make([]string, 0, len(iface.Addrs))
		vpnInterface := false
		for _, raw := range iface.Addrs {
			ip := parseAddrIP(raw)
			if ip == nil {
				continue
			}
			if excludedIPs[ip.String()] {
				vpnInterface = true
				break
			}
			if ip.To4() == nil {
				// Ignore IPv6: link-local fe80::/10, temporary privacy
				// addresses and ULA churn would cause false positives.
				continue
			}
			if ip.IsLinkLocalUnicast() {
				continue
			}
			parts = append(parts, ip.To4().String())
		}
		if vpnInterface || len(parts) == 0 {
			// Skip the tunnel interface and IPv6-only/address-less interfaces.
			continue
		}
		sort.Strings(parts)
		entries = append(entries, fmt.Sprintf("%s|%s|%s|%s",
			lowerName, iface.Flags, iface.HardwareAddr, strings.Join(parts, ",")))
	}
	return hashNetworkEntries(entries)
}

func isIgnoredInterfaceName(lowerName, tunnelLower string) bool {
	if tunnelLower != "" && lowerName == tunnelLower {
		return true
	}
	for _, prefix := range []string{
		"awdl", "llw", "utun", "tun", "tap", "bridge", "veth", "docker", "vethernet",
	} {
		if strings.HasPrefix(lowerName, prefix) {
			return true
		}
	}
	return false
}

func parseAddrIP(raw string) net.IP {
	if ip := net.ParseIP(raw); ip != nil {
		return ip
	}
	if ip, _, err := net.ParseCIDR(raw); err == nil {
		return ip
	}
	return nil
}

func hashNetworkEntries(entries []string) string {
	sorted := append([]string(nil), entries...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\n")))
	return hex.EncodeToString(sum[:8])
}
