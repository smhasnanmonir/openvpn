package ovpn

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
)

// networkPollInterval is how often the network fingerprint is checked.
// Variables so tests can shorten the watcher cadence.
var (
	networkPollInterval  = 3 * time.Second
	networkFingerprintFn = networkFingerprint
)

// startNetworkWatcher starts the portable interface/sleep watcher (D44).
func (s *Session) startNetworkWatcher() {
	go s.watchNetwork(networkPollInterval)
}

func (s *Session) watchNetwork(interval time.Duration) {
	if interval <= 0 {
		interval = networkPollInterval
	}
	previous := networkFingerprintFn()
	lastMono := time.Now()
	lastWall := lastMono.Round(0)
	wasConnected := false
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
			current := networkFingerprintFn()
			monoDelta := now.Sub(lastMono)
			wallDelta := now.Round(0).Sub(lastWall)
			slept := sleepJumpDetected(monoDelta, wallDelta, interval)
			changed := current != previous
			previous = current
			lastMono = now
			lastWall = now.Round(0)

			connected := s.isConnected()
			if connected && !wasConnected {
				// The tunnel interface itself appears as the connection comes
				// up; do not treat that as a network change.
				wasConnected = true
				continue
			}
			wasConnected = connected
			if !connected {
				continue
			}
			if changed || slept {
				s.reconnectForNetworkChange(changed, slept)
			}
		}
	}
}

func (s *Session) ctxDone() <-chan struct{} {
	if s.ctx == nil {
		return nil
	}
	return s.ctx.Done()
}

func (s *Session) isConnected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connected
}

func (s *Session) reconnectForNetworkChange(changed, slept bool) {
	mgmt := s.currentMgmt()
	if mgmt == nil {
		return
	}
	if err := mgmt.Signal("SIGUSR1"); err != nil {
		return
	}
	reason := "Network changed; reconnecting."
	if slept && !changed {
		reason = "System resumed from sleep; reconnecting."
	}
	s.emit(Event{Kind: EventState, State: model.StateReconnecting, Error: reason})
}

// sleepJumpDetected compares the monotonic and wall-clock elapsed time between
// two ticks. A wall-clock jump much larger than the monotonic delta means the
// machine was suspended.
func sleepJumpDetected(monoDelta, wallDelta, interval time.Duration) bool {
	threshold := 2 * interval
	if threshold < 5*time.Second {
		threshold = 5 * time.Second
	}
	return wallDelta-monoDelta > threshold
}

// networkFingerprint hashes the non-loopback interface names, flags, hardware
// addresses and IP addresses. It is portable across Linux, macOS and Windows.
func networkFingerprint() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	entries := make([]string, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		parts := make([]string, 0, len(addrs))
		for _, a := range addrs {
			parts = append(parts, a.String())
		}
		sort.Strings(parts)
		entries = append(entries, fmt.Sprintf("%s|%s|%s|%s",
			iface.Name, iface.HardwareAddr, iface.Flags, strings.Join(parts, ",")))
	}
	return hashNetworkEntries(entries)
}

func hashNetworkEntries(entries []string) string {
	sorted := append([]string(nil), entries...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\n")))
	return hex.EncodeToString(sum[:8])
}
