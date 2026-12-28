package ovpn

import (
	"context"
	"errors"
	"io"
	"runtime"
)

// CleanupKillSwitch runs `helper run --cleanup` through the same privilege
// path as a normal session (direct setuid, sudo with the restricted `run *`
// rule, or pkexec). It is a no-op outside Linux. The helper keeps the
// nftables kill-switch table across retries and removes it only here, on the
// final stop or once at startup to recover from a crash.
func CleanupKillSwitch(ctx context.Context, h HelperInfo) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	if h.Mode == PrivilegeService {
		return nil
	}
	if !h.Available {
		return errors.New("the privileged helper is not available for kill-switch cleanup")
	}
	cmd, err := h.Command([]string{"run", "--cleanup"})
	if err != nil {
		return err
	}
	configureProcessGroup(cmd)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		killProcessGroup(cmd)
		<-done
		return ctx.Err()
	}
}
