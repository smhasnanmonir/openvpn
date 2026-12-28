//go:build !testenv

package main

// envAutoConnect ignores OPENVPN_DESKTOP_AUTOCONNECT in release builds; only a
// build with -tags testenv may auto-connect from the environment.
func envAutoConnect() bool { return false }
