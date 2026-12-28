package ovpn

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/security"
	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
)

// EventKind tells the app what changed.
type EventKind int

const (
	EventState EventKind = iota
	EventLog
	EventStats
	EventDetails
	EventExited
)

// Event is emitted by a running Session.
type Event struct {
	Kind    EventKind
	State   model.VPNState
	Error   string
	Log     model.LogEntry
	Stats   model.TrafficStats
	Details model.ConnectionDetails
}

// Spec describes one connection attempt.
type Spec struct {
	Helper            HelperInfo
	Config            string
	Credentials       model.Credentials
	Settings          settings.Settings
	FallbackDNS       []string
	DataDir           string
	Verb              int
	StaticChallenge   bool
	PerAppMode        string
	PerAppExecutables []string
}

// ErrStopTimeout reports that the session process did not exit after the stop
// deadline. The GUI surfaces this as a "could not stop" state instead of
// blocking forever.
var ErrStopTimeout = errors.New("could not stop OpenVPN")

// Stop timings. They are variables so tests can use short deadlines.
var (
	stopGracePeriod          = 10 * time.Second
	killWaitPeriod           = 3 * time.Second
	serviceStopWait          = 15 * time.Second
	serviceStopWriteDeadline = 3 * time.Second
)

// killProcessFn is replaceable in tests to simulate an unkillable root child
// (for example a pkexec/sudo child whose fallback kill gets EPERM).
var killProcessFn = killProcessGroup

// Session owns one OpenVPN process and its management connection.
type Session struct {
	spec        Spec
	ctx         context.Context
	cmd         *exec.Cmd
	lock        io.Closer
	stdinW      *os.File
	stdinOnce   sync.Once
	outR        io.ReadCloser
	errR        io.ReadCloser
	outClose    sync.Once
	mgmt        *ManagementClient
	mgmtWG      sync.WaitGroup
	events      chan Event
	done        chan struct{}
	tempDir     string
	stopped     chan struct{}
	stopOnce    sync.Once
	stopWatch   sync.Once
	finish      sync.Once
	cleanupOnce sync.Once
	mu          sync.Mutex
	exited      bool
	exitedCh    chan struct{}
	connected   bool
	connectedAt time.Time
	lastSignal  time.Time
	tunName     string
	vpnIPs      []string
	exitErr     string
	stopFailed  bool
	finishErr   string
	logMu       sync.Mutex
	recent      []string
	serviceConn net.Conn
	serviceEnc  *json.Encoder
	serviceMu   sync.Mutex
	emitMu      sync.RWMutex
	eventClosed bool
}

// Start writes the session files, launches the privileged helper (which
// replaces itself with openvpn), and connects to the management interface.
func Start(ctx context.Context, spec Spec) (*Session, error) {
	if strings.TrimSpace(spec.Config) == "" {
		return nil, errors.New("empty OpenVPN configuration")
	}
	if spec.Helper.ServiceAddr != "" {
		return startService(ctx, spec)
	}
	if spec.DataDir == "" {
		return nil, errors.New("no data directory for session files")
	}
	// P2: only pass --exit-on-stdin-eof to a helper that understands it.
	useStdinEOF := helperSupportsStdinEOF(ctx, spec.Helper)
	s, err := startLocal(ctx, spec, useStdinEOF)
	if err != nil && useStdinEOF && helperRejectedStdinFlag(err) {
		// The probe might have been wrong or cached; retry once with the old
		// helper invocation (no flag, no live stdin pipe).
		return startLocal(ctx, spec, false)
	}
	return s, err
}

func localHelperArgs(spec Spec, configPath, mgmtAddr, mgmtPassPath, credsPath, keyPassPath string, useStdinEOF bool) []string {
	args := []string{
		"run",
		"--config", configPath,
		"--management", mgmtAddr,
		"--management-password-file", mgmtPassPath,
		"--require-dns", boolArg(spec.Settings.RequireTunnelDNS),
		"--kill-switch", boolArg(spec.Settings.KillSwitch),
		"--verb", strconv.Itoa(spec.Verb),
	}
	if len(spec.FallbackDNS) > 0 {
		args = append(args, "--fallback-dns", strings.Join(spec.FallbackDNS, ","))
	}
	if spec.PerAppMode != "" && spec.PerAppMode != "off" {
		args = append(args, "--per-app-mode", spec.PerAppMode)
		for _, exe := range spec.PerAppExecutables {
			args = append(args, "--per-app-exec", exe)
		}
	}
	if credsPath != "" {
		args = append(args, "--credentials", credsPath)
	}
	if keyPassPath != "" {
		args = append(args, "--key-password-file", keyPassPath)
	}
	if useStdinEOF {
		// The helper terminates OpenVPN when its stdin reaches EOF. Keeping
		// the write end open lets Stop signal the helper even when management
		// is dead and kill fails with EPERM (D38/D39).
		args = append(args, "--exit-on-stdin-eof")
	}
	return args
}

func startLocal(ctx context.Context, spec Spec, useStdinEOF bool) (*Session, error) {
	if spec.Verb <= 0 {
		spec.Verb = 3
	}
	sessionsDir := filepath.Join(spec.DataDir, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
		return nil, err
	}
	tempDir, err := os.MkdirTemp(sessionsDir, "s-")
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(tempDir, 0o700)
	lock, err := lockSessionDir(tempDir)
	if err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, err
	}

	s := &Session{
		spec:     spec,
		ctx:      ctx,
		events:   make(chan Event, 512),
		done:     make(chan struct{}),
		tempDir:  tempDir,
		stopped:  make(chan struct{}),
		exitedCh: make(chan struct{}),
		lock:     lock,
	}

	configPath := filepath.Join(tempDir, "profile.ovpn")
	if err := writePrivate(configPath, spec.Config); err != nil {
		s.cleanup()
		return nil, err
	}

	password := randomHex(24)
	mgmtPassPath := filepath.Join(tempDir, "management.pass")
	if err := writePrivate(mgmtPassPath, password+"\n"); err != nil {
		s.cleanup()
		return nil, err
	}

	port, err := freePort()
	if err != nil {
		s.cleanup()
		return nil, err
	}
	mgmtAddr := fmt.Sprintf("127.0.0.1:%d", port)

	credsPath := ""
	// Static-challenge profiles answer the username/password/response over the
	// management interface (--management-query-passwords); no auth file is
	// written so OpenVPN cannot wrap an SCRV1 value a second time.
	if !spec.StaticChallenge && (spec.Credentials.Username != "" || spec.Credentials.Password != "" || spec.Credentials.Response != "") {
		credsPath = filepath.Join(tempDir, "credentials")
		if err := writePrivate(credsPath, credentialsFile(spec.Credentials, false)); err != nil {
			s.cleanup()
			return nil, err
		}
	}
	keyPassPath := ""
	if spec.Credentials.PrivateKeyPassword != "" {
		keyPassPath = filepath.Join(tempDir, "key.pass")
		if err := writePrivate(keyPassPath, spec.Credentials.PrivateKeyPassword+"\n"); err != nil {
			s.cleanup()
			return nil, err
		}
	}

	args := localHelperArgs(spec, configPath, mgmtAddr, mgmtPassPath, credsPath, keyPassPath, useStdinEOF)
	cmd, err := spec.Helper.Command(args)
	if err != nil {
		s.cleanup()
		return nil, err
	}
	s.cmd = cmd

	var stdinR *os.File
	if useStdinEOF {
		r, w, err := os.Pipe()
		if err != nil {
			s.cleanup()
			return nil, err
		}
		stdinR = r
		s.stdinW = w
		cmd.Stdin = stdinR
	} else {
		// Old helpers: no live stdin pipe, so OpenVPN cannot block on a
		// console password prompt (P2).
		cmd.Stdin = nil
	}

	outR, outW, err := os.Pipe()
	if err != nil {
		closeFile(stdinR)
		s.cleanup()
		return nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeFile(stdinR)
		_ = outR.Close()
		_ = outW.Close()
		s.cleanup()
		return nil, err
	}
	s.outR = outR
	s.errR = errR
	cmd.Stdout = outW
	cmd.Stderr = errW
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		closeFile(stdinR)
		_ = outW.Close()
		_ = errW.Close()
		_ = outR.Close()
		_ = errR.Close()
		s.cleanup()
		return nil, fmt.Errorf("could not start OpenVPN: %w", err)
	}
	// The child owns its copies; close the parent's write ends so the readers
	// see EOF when the process (and any descendants) exit (P8).
	_ = outW.Close()
	_ = errW.Close()
	closeFile(stdinR)

	readersDone := make(chan struct{})
	var outWG sync.WaitGroup
	outWG.Add(2)
	go func() {
		defer outWG.Done()
		s.readProcessOutput(outR)
	}()
	go func() {
		defer outWG.Done()
		s.readProcessOutput(errR)
	}()
	go func() {
		outWG.Wait()
		close(readersDone)
	}()
	// P11: start the lifecycle goroutine before attaching management so an
	// early process exit is observed during the dial.
	go s.waitLocal(cmd, readersDone)

	mgmtCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	dialCh := make(chan mgmtDialResult, 1)
	go func() {
		mgmt, err := DialManagement(mgmtCtx, mgmtAddr, password, 20*time.Second, AuthCredentials{
			Username: spec.Credentials.Username,
			Password: spec.Credentials.Password,
			Response: spec.Credentials.Response,
		})
		dialCh <- mgmtDialResult{mgmt: mgmt, err: err}
	}()
	select {
	case res := <-dialCh:
		cancel()
		if res.err != nil {
			// D40: stop and reap the child, bounded; surface ErrStopTimeout
			// if it is still alive.
			return nil, s.abortLocal(res.err)
		}
		if !s.attachMgmt(res.mgmt) {
			res.mgmt.Close()
			_ = waitClosedUntil(s.done, time.Now().Add(stopGracePeriod+killWaitPeriod))
			return nil, s.startupError(nil)
		}
		go func() {
			defer s.mgmtWG.Done()
			s.readManagement(res.mgmt)
		}()
		s.startNetworkWatcher()
		return s, nil
	case <-s.exitedCh:
		cancel()
		_ = waitClosedUntil(s.done, time.Now().Add(stopGracePeriod+killWaitPeriod))
		// A concurrently successful dial must not leak its client.
		select {
		case res := <-dialCh:
			if res.mgmt != nil {
				res.mgmt.Close()
			}
		case <-time.After(time.Second):
			go func() {
				if res := <-dialCh; res.mgmt != nil {
					res.mgmt.Close()
				}
			}()
		}
		return nil, s.startupError(nil)
	case <-ctx.Done():
		cancel()
		return nil, s.abortLocal(ctx.Err())
	}
}

type mgmtDialResult struct {
	mgmt *ManagementClient
	err  error
}

// abortLocal stops and reaps a child whose startup failed (D40/P3).
func (s *Session) abortLocal(cause error) error {
	s.stopOnce.Do(func() { close(s.stopped) })
	s.closeStdin()
	s.mu.Lock()
	cmd := s.cmd
	s.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		killProcessFn(cmd)
	}
	if !waitClosedUntil(s.done, time.Now().Add(stopGracePeriod+killWaitPeriod)) {
		if cmd != nil && cmd.Process != nil {
			killProcessFn(cmd)
		}
		base := fmt.Errorf("%w: %v", ErrStopTimeout, cause)
		if detail := s.recentOutput(); detail != "" {
			return fmt.Errorf("%w\nOpenVPN output:\n%s", base, detail)
		}
		return base
	}
	return s.startupError(cause)
}

func (s *Session) startupError(cause error) error {
	s.mu.Lock()
	exitErr := s.exitErr
	s.mu.Unlock()
	detail := s.recentOutput()
	if cause == nil {
		if exitErr != "" {
			cause = errors.New(exitErr)
		} else {
			cause = errors.New("OpenVPN exited during startup")
		}
	}
	if detail != "" {
		return fmt.Errorf("%w\nOpenVPN output:\n%s", cause, detail)
	}
	return cause
}

func waitClosedUntil(ch <-chan struct{}, deadline time.Time) bool {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	t := time.NewTimer(remaining)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
		return false
	}
}

func closeFile(f *os.File) {
	if f != nil {
		_ = f.Close()
	}
}

// waitLocal reaps the local helper/OpenVPN process and closes the session once
// all output and management readers have finished.
func (s *Session) waitLocal(cmd *exec.Cmd, readersDone <-chan struct{}) {
	waitErr := cmd.Wait()
	s.mu.Lock()
	if waitErr != nil {
		s.exitErr = waitErr.Error()
	}
	s.mu.Unlock()
	s.markExited()
	mgmt := s.currentMgmt()
	if mgmt != nil {
		mgmt.Close()
	}
	// P8: wait a bounded time for the readers so normal exits still deliver
	// their last lines (D41), then close the read ends if a descendant is
	// holding the pipe open.
	select {
	case <-readersDone:
	case <-time.After(2 * time.Second):
		s.closeOutputReaders()
		select {
		case <-readersDone:
		case <-time.After(2 * time.Second):
		}
	}
	s.mgmtWG.Wait()
	s.closeStdin()
	s.cleanup()
	s.mu.Lock()
	errText := s.exitErr
	s.mu.Unlock()
	if s.isStopped() {
		errText = ""
	}
	s.finish.Do(func() {
		s.emit(Event{Kind: EventExited, Error: errText})
		s.closeEvents()
	})
}

func (s *Session) closeOutputReaders() {
	s.outClose.Do(func() {
		if s.outR != nil {
			_ = s.outR.Close()
		}
		if s.errR != nil {
			_ = s.errR.Close()
		}
	})
}

func (s *Session) attachMgmt(mgmt *ManagementClient) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exited {
		return false
	}
	s.mgmtWG.Add(1)
	s.mgmt = mgmt
	return true
}

func (s *Session) markExited() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.exited {
		s.exited = true
		s.connected = false
		close(s.exitedCh)
	}
}

func (s *Session) isStopped() bool {
	select {
	case <-s.stopped:
		return true
	default:
		return false
	}
}

func (s *Session) currentMgmt() *ManagementClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mgmt
}

func (s *Session) closeStdin() {
	s.stdinOnce.Do(func() {
		if s.stdinW != nil {
			_ = s.stdinW.Close()
		}
	})
}

// Events is closed when the process exits and all events were delivered.
func (s *Session) Events() <-chan Event { return s.events }

// Done is closed after Events, once the session files and child are cleaned up.
func (s *Session) Done() <-chan struct{} { return s.done }

// Stop asks OpenVPN to disconnect, then kills it if it does not exit. It is
// safe to call more than once.
func (s *Session) Stop() {
	s.stopOnce.Do(func() {
		close(s.stopped)
	})
	s.mu.Lock()
	service := s.serviceConn != nil
	mgmt := s.mgmt
	exited := s.exited
	cmd := s.cmd
	s.mu.Unlock()
	if service {
		if exited {
			return
		}
		if mgmt != nil {
			_ = mgmt.Signal("SIGTERM")
		}
		s.sendServiceStop()
		// Keep reading until the service confirms the child exited (D18).
		// Snapshot the timeout before spawning the goroutine so it never reads
		// the package-level timing variable concurrently with tests changing it.
		wait := serviceStopWait
		s.stopWatch.Do(func() {
			go func() {
				select {
				case <-s.done:
					return
				case <-time.After(wait):
				}
				s.mu.Lock()
				if s.exited {
					s.mu.Unlock()
					return
				}
				s.stopFailed = true
				s.mu.Unlock()
				s.finishService(ErrStopTimeout.Error() + ": the helper service did not confirm that OpenVPN exited.")
			}()
		})
		return
	}
	if mgmt != nil {
		_ = mgmt.Signal("SIGTERM")
	}
	// Closing stdin is the helper's stop signal (D38) and also the fallback
	// when the management interface is dead and kill fails with EPERM (D39).
	s.closeStdin()
	if exited || cmd == nil || cmd.Process == nil {
		return
	}
	// Snapshot the timings and kill hook before spawning the goroutine so it
	// never reads the package-level variables concurrently with tests
	// changing them.
	grace, killWait := stopGracePeriod, killWaitPeriod
	killFn := killProcessFn
	s.stopWatch.Do(func() {
		go s.stopLocal(cmd, grace, killWait, killFn)
	})
}

func (s *Session) stopLocal(cmd *exec.Cmd, grace, killWait time.Duration, killFn func(*exec.Cmd)) {
	if s.waitExited(grace) {
		return
	}
	killFn(cmd)
	if s.waitExited(killWait) {
		return
	}
	// The child is still alive (for example a root OpenVPN whose parent was
	// pkexec/sudo and the fallback kill got EPERM). Surface the failure
	// instead of leaving the UI "Disconnecting" forever.
	s.mu.Lock()
	s.stopFailed = true
	s.mu.Unlock()
	msg := ErrStopTimeout.Error() + ": OpenVPN did not exit after SIGTERM and the fallback kill failed; it may still be running as root."
	if mgmt := s.currentMgmt(); mgmt != nil {
		mgmt.Close()
	}
	s.closeOutputReaders()
	s.cleanup()
	s.finish.Do(func() {
		s.emit(Event{Kind: EventExited, Error: msg})
		s.closeEvents()
	})
}

func (s *Session) waitExited(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-s.exitedCh:
		return true
	case <-t.C:
		return false
	}
}

func (s *Session) recentOutput() string {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	return strings.Join(s.recent, "\n")
}

func (s *Session) emit(ev Event) {
	s.emitMu.RLock()
	defer s.emitMu.RUnlock()
	if s.eventClosed {
		return
	}
	ctxDone := (<-chan struct{})(nil)
	if s.ctx != nil {
		ctxDone = s.ctx.Done()
	}
	select {
	case s.events <- ev:
	case <-s.stopped:
		// Keep the final EventExited even after Stop: the app needs to learn
		// that the process is gone.
		if ev.Kind == EventExited {
			select {
			case s.events <- ev:
			case <-time.After(2 * time.Second):
			}
		}
	case <-ctxDone:
		if ev.Kind == EventExited {
			select {
			case s.events <- ev:
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (s *Session) closeEvents() {
	s.emitMu.Lock()
	if s.eventClosed {
		s.emitMu.Unlock()
		return
	}
	s.eventClosed = true
	close(s.events)
	s.emitMu.Unlock()
	close(s.done)
}

func (s *Session) readProcessOutput(r interface{ Read([]byte) (int, error) }) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		if details, ok := parseHelperDetails(line); ok {
			s.emit(Event{Kind: EventDetails, Details: details})
			continue
		}
		level := classifyLog(line)
		clean := security.Sanitize(line)
		s.logMu.Lock()
		s.recent = append(s.recent, clean)
		if len(s.recent) > 40 {
			s.recent = s.recent[len(s.recent)-40:]
		}
		s.logMu.Unlock()
		s.emit(Event{Kind: EventLog, Log: model.LogEntry{
			Time:    time.Now(),
			Level:   level,
			Message: clean,
		}})
		if strings.Contains(line, "AUTH_FAILED") {
			s.emit(Event{Kind: EventState, State: model.StateAuthFailed, Error: "authentication failed"})
		}
	}
}

func (s *Session) readManagement(mgmt *ManagementClient) {
	for ev := range mgmt.Events() {
		switch ev.Kind {
		case "state":
			if ev.State == "" {
				continue
			}
			state, ok := stateFromManagement(ev.State, ev.Description)
			if !ok {
				continue
			}
			s.mu.Lock()
			wasConnected := s.connected
			s.connected = state == model.StateConnected
			if state == model.StateConnected {
				if !wasConnected {
					s.connectedAt = time.Now()
				}
				if ev.TunName != "" {
					s.tunName = ev.TunName
				}
				var ips []string
				if ev.LocalIP != "" {
					ips = append(ips, ev.LocalIP)
				}
				s.vpnIPs = ips
			}
			s.mu.Unlock()
			var errText string
			if state == model.StateAuthFailed {
				errText = "authentication failed"
			}
			s.emit(Event{Kind: EventState, State: state, Error: errText})
			if state == model.StateConnected {
				d := model.ConnectionDetails{
					ServerIP:   ev.RemoteIP,
					ServerPort: ev.RemotePort,
					TunName:    ev.TunName,
				}
				if isIPv4(ev.LocalIP) {
					d.VPNIP4 = ev.LocalIP
				} else if isIPv6(ev.LocalIP) {
					d.VPNIP6 = ev.LocalIP
				}
				s.emit(Event{Kind: EventDetails, Details: d})
			}
		case "bytecount":
			s.emit(Event{Kind: EventStats, Stats: model.TrafficStats{
				BytesIn:  ev.BytesIn,
				BytesOut: ev.BytesOut,
			}})
		case "log":
			s.emit(Event{Kind: EventLog, Log: model.LogEntry{
				Time:    time.Now(),
				Level:   ev.LogLevel,
				Message: security.Sanitize(ev.Message),
			}})
		case "raw":
			s.emit(Event{Kind: EventLog, Log: model.LogEntry{
				Time:    time.Now(),
				Level:   model.LogInfo,
				Message: "management: " + security.Sanitize(ev.Message),
			}})
		case "auth-failed":
			s.emit(Event{Kind: EventState, State: model.StateAuthFailed, Error: ev.Message})
		case "error":
			s.emit(Event{Kind: EventLog, Log: model.LogEntry{
				Time:    time.Now(),
				Level:   model.LogError,
				Message: security.Sanitize(ev.Message),
			}})
			s.emit(Event{Kind: EventState, State: model.StateAuthFailed, Error: ev.Message})
		}
	}
}

func stateFromManagement(state, description string) (model.VPNState, bool) {
	up := strings.ToUpper(state)
	desc := strings.ToUpper(description)
	if strings.Contains(desc, "AUTH_FAILED") {
		return model.StateAuthFailed, true
	}
	switch up {
	case "CONNECTED":
		return model.StateConnected, true
	case "RECONNECTING":
		return model.StateReconnecting, true
	case "EXITING":
		return model.StateDisconnecting, true
	case "CONNECTING", "RESOLVE", "TCP_CONNECT", "WAIT", "AUTH", "GET_CONFIG", "ASSIGN_IP", "ADD_ROUTES":
		return model.StateConnecting, true
	default:
		return "", false
	}
}

func classifyLog(line string) model.LogLevel {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, "auth_failed"),
		strings.Contains(lower, "error"),
		strings.Contains(lower, "fatal"),
		strings.Contains(lower, "cannot open tun"),
		strings.Contains(lower, "tls error"),
		strings.Contains(lower, "certificate verify failed"):
		return model.LogError
	case strings.Contains(lower, "warning"),
		strings.Contains(lower, "warn"):
		return model.LogWarn
	default:
		return model.LogInfo
	}
}

// parseHelperDetails reads the DNS status line printed by the helper's route-up
// script, for example:
//
//	[openvpn-desktop] dns=1.1.1.1,8.8.8.8 fallback=0
func parseHelperDetails(line string) (model.ConnectionDetails, bool) {
	const prefix = "[openvpn-desktop] dns="
	if !strings.HasPrefix(line, prefix) {
		return model.ConnectionDetails{}, false
	}
	rest := strings.TrimPrefix(line, prefix)
	parts := strings.Fields(rest)
	d := model.ConnectionDetails{}
	if len(parts) > 0 {
		d.DNSServers = strings.TrimSuffix(parts[0], ",")
	}
	for _, p := range parts {
		if p == "fallback=1" {
			d.DNSFallback = true
		}
	}
	return d, true
}

func writePrivate(path, content string) error {
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func credentialsFile(c model.Credentials, staticChallenge bool) string {
	// Static-challenge profiles use --management-query-passwords instead of an
	// auth file (OpenVPN would otherwise wrap the response on stdin a second
	// time). The file always holds the plain username/password.
	_ = staticChallenge
	return c.Username + "\n" + c.Password + "\n"
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

func boolArg(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func isIPv4(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil
}

func isIPv6(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() == nil
}

// SweepSessions removes leftover session directories from a previous crash,
// overwriting credential files before unlinking them (D43).
func SweepSessions(dataDir string) error {
	if dataDir == "" {
		return nil
	}
	dir := filepath.Join(dataDir, "sessions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() && sessionDirLocked(p) {
			// A live instance owns this session directory (P6).
			continue
		}
		overwriteTree(p)
		_ = os.RemoveAll(p)
	}
	return nil
}

func overwriteTree(path string) {
	st, err := os.Lstat(path)
	if err != nil {
		return
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return
	}
	if !st.IsDir() {
		overwriteFile(path)
		return
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return
	}
	for _, e := range entries {
		overwriteTree(filepath.Join(path, e.Name()))
	}
}

func overwriteFile(path string) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > 1<<20 {
		return
	}
	f, err := openForOverwrite(path, st)
	if err != nil {
		return
	}
	zeros := make([]byte, st.Size())
	_, _ = f.Write(zeros)
	_ = f.Sync()
	_ = f.Close()
}

func (s *Session) cleanup() {
	s.cleanupOnce.Do(func() {
		if s.lock != nil {
			_ = s.lock.Close()
			s.lock = nil
		}
		if s.tempDir == "" {
			return
		}
		// Best-effort overwrite of the credential files before unlinking them.
		for _, name := range []string{"credentials", "key.pass", "management.pass"} {
			p := filepath.Join(s.tempDir, name)
			st, err := os.Lstat(p)
			if err != nil || !st.Mode().IsRegular() {
				continue
			}
			f, err := openForOverwrite(p, st)
			if err != nil {
				continue
			}
			zeros := make([]byte, st.Size())
			_, _ = f.Write(zeros)
			_ = f.Sync()
			_ = f.Close()
		}
		_ = os.RemoveAll(s.tempDir)
	})
}
