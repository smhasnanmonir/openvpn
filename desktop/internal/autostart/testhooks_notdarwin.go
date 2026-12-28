//go:build !darwin

package autostart

// SetLaunchAgentForTest is a no-op on platforms without macOS LaunchAgents.
func SetLaunchAgentForTest(string, string) (restore func()) { return func() {} }
