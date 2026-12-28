package ovpn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/security"
	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

// startService starts a session through the installed privileged helper
// service (Windows/macOS). The management interface remains TCP loopback.
func startService(ctx context.Context, spec Spec) (*Session, error) {
	if spec.Helper.ServiceAddr == "" || spec.Helper.ServiceToken == "" {
		return nil, fmt.Errorf("the helper service endpoint or token is missing")
	}
	if spec.Verb <= 0 {
		spec.Verb = 3
	}
	password := randomHex(24)
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	mgmtAddr := fmt.Sprintf("127.0.0.1:%d", port)

	// Service dial with the mutual-auth handshake (D12).
	conn, err := serviceproto.Dial(ctx, serviceproto.Config{Addr: spec.Helper.ServiceAddr, Token: spec.Helper.ServiceToken, Endpoint: spec.Helper.ServiceEndpoint})
	if err != nil {
		return nil, fmt.Errorf("connect to the helper service: %w", err)
	}
	s := &Session{
		spec:        spec,
		ctx:         ctx,
		events:      make(chan Event, 512),
		done:        make(chan struct{}),
		stopped:     make(chan struct{}),
		exitedCh:    make(chan struct{}),
		serviceConn: conn,
		serviceEnc:  json.NewEncoder(conn),
	}
	job := serviceproto.Job{
		Config:             spec.Config,
		Username:           spec.Credentials.Username,
		Password:           spec.Credentials.Password,
		PrivateKeyPassword: spec.Credentials.PrivateKeyPassword,
		Response:           spec.Credentials.Response,
		ManagementAddr:     mgmtAddr,
		ManagementPassword: password,
		RequireDNS:         spec.Settings.RequireTunnelDNS,
		FallbackDNS:        spec.FallbackDNS,
		KillSwitch:         spec.Settings.KillSwitch,
		PerAppMode:         spec.PerAppMode,
		PerAppExecutables:  spec.PerAppExecutables,
		Verb:               spec.Verb,
		StaticChallenge:    spec.StaticChallenge,
	}
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := s.serviceEnc.Encode(job); err != nil {
		conn.Close()
		return nil, fmt.Errorf("send the helper service job: %w", err)
	}
	_ = conn.SetWriteDeadline(time.Time{})
	// End of service dial / token block.

	go s.readServiceEvents(conn)

	mgmtCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	dialCh := make(chan mgmtDialResult, 1)
	go func() {
		mgmt, err := DialManagement(mgmtCtx, mgmtAddr, password, 20*time.Second, AuthCredentials{
			Username: spec.Credentials.Username,
			Password: spec.Credentials.Password,
			Response: spec.Credentials.Response,
		})
		dialCh <- mgmtDialResult{mgmt: mgmt, err: err}
	}()
	// P10: if we leave before consuming dialCh, close a concurrently
	// successful management client instead of leaking it.
	drainDial := func() {
		go func() {
			if res := <-dialCh; res.mgmt != nil {
				res.mgmt.Close()
			}
		}()
	}

	select {
	case <-ctx.Done():
		drainDial()
		s.sendServiceStop()
		// P3: wait for the service to confirm the child exited before
		// finishing the session; do not let a second OpenVPN start while the
		// first is still shutting down.
		if !waitClosedUntil(s.done, time.Now().Add(serviceStopWait)) {
			s.mu.Lock()
			s.stopFailed = true
			s.mu.Unlock()
			s.finishService(ErrStopTimeout.Error() + ": the helper service did not confirm that OpenVPN exited.")
		}
		return nil, ctx.Err()
	case <-s.done:
		// D17: the service reported an error or exited before the management
		// interface came up. Return its actual error text so the app can
		// classify it instead of retrying a 20s management timeout.
		drainDial()
		s.mu.Lock()
		errText := s.finishErr
		s.mu.Unlock()
		if errText == "" {
			errText = "the helper service exited before OpenVPN started"
		}
		return nil, errors.New(errText)
	case res := <-dialCh:
		if res.err != nil {
			s.sendServiceStop()
			s.finishService(res.err.Error())
			return nil, res.err
		}
		if !s.attachMgmt(res.mgmt) {
			res.mgmt.Close()
			s.mu.Lock()
			errText := s.finishErr
			s.mu.Unlock()
			if errText == "" {
				errText = "the helper service stopped before OpenVPN started"
			}
			return nil, errors.New(errText)
		}
		go func() {
			defer s.mgmtWG.Done()
			s.readManagement(res.mgmt)
		}()
		s.startNetworkWatcher()
		return s, nil
	}
}

func (s *Session) readServiceEvents(conn net.Conn) {
	dec := json.NewDecoder(conn)
	for {
		var msg serviceproto.Message
		if err := dec.Decode(&msg); err != nil {
			s.mu.Lock()
			stopFailed := s.stopFailed
			s.mu.Unlock()
			if stopFailed {
				s.finishService(ErrStopTimeout.Error() + ": the helper service disconnected before confirming that OpenVPN exited.")
			} else {
				s.finishService("helper service disconnected")
			}
			return
		}
		switch msg.Type {
		case "log":
			if details, ok := parseHelperDetails(msg.Line); ok {
				s.emit(Event{Kind: EventDetails, Details: details})
				continue
			}
			clean := security.Sanitize(msg.Line)
			s.logMu.Lock()
			s.recent = append(s.recent, clean)
			if len(s.recent) > 40 {
				s.recent = s.recent[len(s.recent)-40:]
			}
			s.logMu.Unlock()
			s.emit(Event{Kind: EventLog, Log: model.LogEntry{Time: time.Now(), Level: classifyLog(msg.Line), Message: clean}})
		case "error":
			s.emit(Event{Kind: EventLog, Log: model.LogEntry{Time: time.Now(), Level: model.LogError, Message: msg.Error}})
			s.finishService(msg.Error)
			return
		case "exit":
			s.finishService(msg.Error)
			return
		}
	}
}

func (s *Session) sendServiceStop() {
	s.mu.Lock()
	conn := s.serviceConn
	enc := s.serviceEnc
	s.mu.Unlock()
	if conn == nil || enc == nil {
		return
	}
	s.serviceMu.Lock()
	defer s.serviceMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(serviceStopWriteDeadline))
	_ = enc.Encode(serviceproto.Message{Type: "stop"})
}

func (s *Session) finishService(errText string) {
	s.finish.Do(func() {
		s.mu.Lock()
		s.finishErr = errText
		s.exited = true
		s.connected = false
		select {
		case <-s.exitedCh:
		default:
			close(s.exitedCh)
		}
		mgmt := s.mgmt
		conn := s.serviceConn
		s.mu.Unlock()
		if mgmt != nil {
			mgmt.Close()
		}
		s.mgmtWG.Wait()
		if conn != nil {
			_ = conn.Close()
		}
		s.emit(Event{Kind: EventExited, Error: errText})
		s.closeEvents()
	})
}
