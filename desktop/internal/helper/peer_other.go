//go:build !darwin

package helper

import (
	"net"

	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

func checkServicePeer(net.Conn, serviceproto.Config) error { return nil }
