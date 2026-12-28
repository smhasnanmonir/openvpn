//go:build linux

package helper

// Persistent root-only state so DNS backups survive a reboot.
func stateDir() string { return "/var/lib/openvpn-desktop" }
