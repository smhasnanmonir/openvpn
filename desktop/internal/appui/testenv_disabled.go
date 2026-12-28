//go:build !testenv

package appui

// envPassphrase ignores OPENVPN_DESKTOP_PASSPHRASE in release builds; only a
// build with -tags testenv may auto-unlock the vault from the environment.
func envPassphrase() string { return "" }
