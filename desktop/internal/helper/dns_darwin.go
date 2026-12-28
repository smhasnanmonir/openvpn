//go:build darwin

package helper

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// macDNSServiceState is the previous resolver configuration of one active
// macOS network service.
type macDNSServiceState struct {
	Service       string   `json:"service"`
	Servers       []string `json:"servers,omitempty"`
	Search        []string `json:"search,omitempty"`
	SearchChanged bool     `json:"searchChanged,omitempty"`
}

// macDNSState holds all services changed by a session. The legacy
// single-service fields allow a state file written by an older version to be
// restored after an upgrade.
type macDNSState struct {
	Services      []macDNSServiceState `json:"services,omitempty"`
	Service       string               `json:"service,omitempty"`
	Servers       []string             `json:"servers,omitempty"`
	Search        []string             `json:"search,omitempty"`
	SearchChanged bool                 `json:"searchChanged,omitempty"`
}

func (s macDNSState) serviceStates() []macDNSServiceState {
	if len(s.Services) > 0 {
		return s.Services
	}
	if s.Service != "" {
		return []macDNSServiceState{{Service: s.Service, Servers: s.Servers, Search: s.Search, SearchChanged: s.SearchChanged}}
	}
	return nil
}

func macDNSStatePath(dev string) string {
	return filepath.Join(StateDir, "dns-macos-"+sanitizeDev(dev)+".json")
}

func writeFileExclusive(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		_ = os.Remove(path)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

// macActiveServices returns every enabled network service that currently has
// an IP address. Applying DNS to all of them avoids leaking through the
// primary service when redirect-gateway changes the default route.
func macActiveServices() ([]string, error) {
	networksetup, err := findTrusted("networksetup")
	if err != nil {
		return nil, err
	}
	out, err := runTrustedOutput(networksetup, "-listallnetworkservices")
	if err != nil {
		return nil, err
	}
	var active []string
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.Contains(line, "denotes") || strings.HasPrefix(line, "*") {
			continue
		}
		info, err := runTrustedOutput(networksetup, "-getinfo", line)
		if err != nil {
			continue
		}
		if serviceHasIP(info) {
			active = append(active, line)
		}
	}
	return active, nil
}

func serviceHasIP(info string) bool {
	for _, raw := range strings.Split(info, "\n") {
		line := strings.TrimSpace(raw)
		lower := strings.ToLower(line)
		if !strings.HasPrefix(lower, "ip address:") && !strings.HasPrefix(lower, "ipv6 ip address:") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		value := strings.TrimSpace(parts[1])
		if value == "" || strings.EqualFold(value, "none") {
			continue
		}
		return true
	}
	return false
}

// applyDNS configures every active network service with networksetup. macOS
// resolves DNS per service, not per utun link, so the resolvers apply to all
// active services. The first original configuration seen for a session is
// saved (O_EXCL) and restored on teardown; a persist-tun restart does not
// overwrite the saved original.
func applyDNS(dev string, servers, domains []string, full bool) error {
	_ = full
	services, err := macActiveServices()
	if err != nil {
		return err
	}
	if len(services) == 0 {
		return errors.New("could not find an active macOS network service with an IP address")
	}
	statePath := macDNSStatePath(dev)
	if _, err := os.Stat(statePath); os.IsNotExist(err) {
		var state macDNSState
		for _, service := range services {
			oldServers, err := macGetList("-getdnsservers", service)
			if err != nil {
				return err
			}
			oldSearch, err := macGetList("-getsearchdomains", service)
			if err != nil {
				return err
			}
			entry := macDNSServiceState{Service: service, Servers: oldServers, Search: oldSearch}
			if len(domains) > 0 {
				entry.SearchChanged = true
			}
			state.Services = append(state.Services, entry)
		}
		data, _ := json.Marshal(state)
		if err := writeFileExclusive(statePath, data, 0o600); err != nil && !os.IsExist(err) {
			return err
		}
	}
	var applied []macDNSServiceState
	for _, service := range services {
		serversBefore, _ := macGetList("-getdnsservers", service)
		searchBefore, _ := macGetList("-getsearchdomains", service)
		if err := macSetList("-setdnsservers", service, servers); err != nil {
			restoreAppliedServices(applied)
			return err
		}
		entry := macDNSServiceState{Service: service, Servers: serversBefore, Search: searchBefore, SearchChanged: len(domains) > 0}
		if len(domains) > 0 {
			if err := macSetList("-setsearchdomains", service, domains); err != nil {
				restoreAppliedServices(append(applied, entry))
				return err
			}
		}
		applied = append(applied, entry)
	}
	return nil
}

func restoreAppliedServices(states []macDNSServiceState) {
	for _, state := range states {
		_ = macSetList("-setdnsservers", state.Service, state.Servers)
		if state.SearchChanged {
			_ = macSetList("-setsearchdomains", state.Service, state.Search)
		}
	}
}

func revertDNS(dev string) {
	path := macDNSStatePath(dev)
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var state macDNSState
	if json.Unmarshal(data, &state) != nil {
		_ = os.Remove(path)
		return
	}
	restoreAppliedServices(state.serviceStates())
	_ = os.Remove(path)
}

func restoreResolvBackup() error { return nil }

// restoreStaleDNS restores the resolver state left by a crashed helper or a
// force-killed OpenVPN process. The session's dns-down normally does this; a
// service restart or `cleanup` uses this path.
func restoreStaleDNS() {
	files, _ := filepath.Glob(filepath.Join(StateDir, "dns-macos-*.json"))
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var state macDNSState
		if json.Unmarshal(data, &state) == nil {
			restoreAppliedServices(state.serviceStates())
		}
		_ = os.Remove(path)
	}
}

func macGetList(flag, service string) ([]string, error) {
	networksetup, err := findTrusted("networksetup")
	if err != nil {
		return nil, err
	}
	out, err := runTrustedOutput(networksetup, flag, service)
	if err != nil {
		return nil, err
	}
	if strings.Contains(strings.ToLower(out), "aren't any") {
		return nil, nil
	}
	var values []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			values = append(values, line)
		}
	}
	return values, nil
}

func macSetList(flag, service string, values []string) error {
	networksetup, err := findTrusted("networksetup")
	if err != nil {
		return err
	}
	args := []string{flag, service}
	if len(values) == 0 {
		args = append(args, "Empty")
	} else {
		args = append(args, values...)
	}
	if err := runTrusted(networksetup, args...); err != nil {
		return fmt.Errorf("networksetup %s: %w", flag, err)
	}
	return nil
}
