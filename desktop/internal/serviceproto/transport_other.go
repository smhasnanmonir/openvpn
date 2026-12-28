//go:build !windows && !darwin

package serviceproto

import (
	"context"
	"fmt"
	"net"
	"time"
)

func checkLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid service address: %w", err)
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return fmt.Errorf("the helper service must listen on loopback")
	}
	return nil
}

// Listen binds the service endpoint. On Linux (used by the live test path)
// this is the loopback TCP address from the config.
func Listen(cfg Config) (net.Listener, error) {
	addr := cfg.Addr
	if cfg.Endpoint != "" {
		addr = cfg.Endpoint
	}
	if err := checkLoopback(addr); err != nil {
		return nil, err
	}
	return net.Listen("tcp", addr)
}

func dialTransport(ctx context.Context, cfg Config) (net.Conn, error) {
	addr := cfg.Addr
	if cfg.Endpoint != "" {
		addr = cfg.Endpoint
	}
	if err := checkLoopback(addr); err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	return d.DialContext(ctx, "tcp", addr)
}

func ProcessUserSID() (string, error) { return "", nil }
