//go:build testenv

package appui

import "os"

// envPassphrase is only honored by development/test builds built with
// -tags testenv. Release builds ignore OPENVPN_DESKTOP_PASSPHRASE.
func envPassphrase() string { return os.Getenv("OPENVPN_DESKTOP_PASSPHRASE") }
