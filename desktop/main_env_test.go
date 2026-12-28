//go:build !testenv

package main

import "testing"

func TestEnvAutoConnectIgnoredInReleaseBuilds(t *testing.T) {
	t.Setenv("OPENVPN_DESKTOP_AUTOCONNECT", "1")
	if envAutoConnect() {
		t.Fatal("OPENVPN_DESKTOP_AUTOCONNECT is honored in a release build")
	}
}

func TestShouldStartHidden(t *testing.T) {
	if !shouldStartHidden(true, false) {
		t.Fatal("--autoconnect should start hidden when the tray exists")
	}
	if !shouldStartHidden(false, true) {
		t.Fatal("--hidden should start hidden")
	}
	if shouldStartHidden(false, false) {
		t.Fatal("a normal launch should show the window")
	}
}
