//go:build testenv

package main

import "os"

// envAutoConnect is only honored by development/test builds built with
// -tags testenv. Release builds ignore OPENVPN_DESKTOP_AUTOCONNECT.
func envAutoConnect() bool { return os.Getenv("OPENVPN_DESKTOP_AUTOCONNECT") == "1" }
