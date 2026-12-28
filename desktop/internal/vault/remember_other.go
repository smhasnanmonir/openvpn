//go:build !windows && !linux

package vault

// RememberSupported is false here: without a leak-free credential-store path
// the auto-generated key falls back to a 0600 file next to the data file.
func RememberSupported() bool { return false }

// SaveRemembered reports that the system credential store is unavailable.
func SaveRemembered(string, string) error { return ErrRememberUnsupported }

// LoadRemembered returns "" because the system credential store is unavailable.
func LoadRemembered(string) string { return "" }

// ClearRemembered removes any stale file left by another platform.
func ClearRemembered(vaultPath string) error { return removeRemembered(vaultPath) }
