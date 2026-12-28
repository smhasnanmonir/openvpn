//go:build !linux && !darwin && !windows

package helper

// Unsupported platform: refuse to run rather than using /tmp.
func stateDir() string { return "" }
