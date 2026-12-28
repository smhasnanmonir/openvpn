//go:build !windows

package vault

func secureDataDir(string) error    { return nil }
func repairFileAccess(string) error { return nil }
