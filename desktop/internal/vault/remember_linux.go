//go:build linux

package vault

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const rememberService = "openvpn-desktop-vault"

// rememberTimeout bounds secret-tool so a wedged keyring cannot hang startup
// (D46). It is a variable so a test can shorten it.
var rememberTimeout = 5 * time.Second

// RememberSupported reports whether libsecret is available. secret-tool reads
// the secret from stdin, so the password never appears in the process list.
func RememberSupported() bool {
	_, err := exec.LookPath("secret-tool")
	return err == nil
}

// SaveRemembered stores the auto-open secret in the login keyring.
func SaveRemembered(vaultPath, password string) error {
	if !RememberSupported() {
		return ErrRememberUnsupported
	}
	ctx, cancel := context.WithTimeout(context.Background(), rememberTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "secret-tool", "store",
		"--label", "OpenVPN Desktop vault",
		"service", rememberService, "vault", vaultPath)
	cmd.Stdin = strings.NewReader(password)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("secret-tool store: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// LoadRemembered returns the stored password, or "" when there is none.
func LoadRemembered(vaultPath string) string {
	ctx, cancel := context.WithTimeout(context.Background(), rememberTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "secret-tool", "lookup",
		"service", rememberService, "vault", vaultPath).Output()
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(out), "\n")
}

// ClearRemembered removes the stored password.
func ClearRemembered(vaultPath string) error {
	if RememberSupported() {
		ctx, cancel := context.WithTimeout(context.Background(), rememberTimeout)
		_ = exec.CommandContext(ctx, "secret-tool", "clear",
			"service", rememberService, "vault", vaultPath).Run()
		cancel()
	}
	return removeRemembered(vaultPath)
}
