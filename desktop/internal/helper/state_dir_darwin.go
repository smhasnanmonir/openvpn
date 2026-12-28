//go:build darwin

package helper

// Persistent root-only state so DNS backups survive a reboot.
func stateDir() string { return "/Library/Application Support/OpenVPN Desktop/state" }
