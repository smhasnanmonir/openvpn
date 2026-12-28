//go:build !windows

package autostart

// SetRunValueNameForTest is a no-op on platforms without the Windows Run key.
func SetRunValueNameForTest(string) (restore func()) { return func() {} }
