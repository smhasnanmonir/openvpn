//go:build darwin

package helper

import (
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/unix"

	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

// checkServicePeer verifies the connecting Unix socket peer: only root or the
// installing GUI user may proceed. It runs before a connection takes one of
// the bounded service semaphore slots.
func checkServicePeer(conn net.Conn, cfg serviceproto.Config) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("the helper service expected a Unix socket connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Xucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return err
	}
	if credErr != nil {
		return credErr
	}
	if peerAllowed(int(cred.Uid), cfg.UserUID) {
		return nil
	}
	return fmt.Errorf("peer uid %d is not root or the installing user", cred.Uid)
}
