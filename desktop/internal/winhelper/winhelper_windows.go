//go:build windows

// Package winhelper runs the OpenVPN Desktop helper as a Windows service. The
// service runs as LocalSystem and starts OpenVPN for the GUI; installation is
// in internal/serviceinstall.
package winhelper

import (
	"context"
	"fmt"
	"time"

	"golang.org/x/sys/windows/svc"

	"github.com/smhasnanmonir/openvpn/desktop/internal/helper"
)

const Name = "OpenVPNDesktopHelper"

type serviceHandler struct {
	configPath string
}

func (h *serviceHandler) Execute(args []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- helper.ServeContext(ctx, h.configPath) }()
	changes <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	stop := func() (bool, uint32) {
		changes <- svc.Status{State: svc.StopPending}
		cancel()
		// Give ServeContext time to terminate its run children and drain
		// them; the Job Object kills anything left when the service exits.
		select {
		case err := <-errCh:
			if err != nil {
				return false, 1
			}
			return false, 0
		case <-time.After(15 * time.Second):
			return false, 1
		}
	}
	for {
		select {
		case req := <-requests:
			switch req.Cmd {
			case svc.Interrogate:
				changes <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				return stop()
			}
		case err := <-errCh:
			if err != nil {
				return false, 1
			}
			return false, 0
		}
	}
}

// RunService runs the helper as the Windows service dispatcher.
func RunService(configPath string) error {
	if configPath == "" {
		return fmt.Errorf("a service config path is required")
	}
	return svc.Run(Name, &serviceHandler{configPath: configPath})
}
