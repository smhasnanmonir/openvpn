package ovpn

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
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
	stdinW      *os.File
	stdinOnce   sync.Once
	outR        io.ReadCloser
	errR        io.ReadCloser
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

	s := &Session{
		spec:     spec,
		ctx:      ctx,
		events:   make(chan Event, 512),
		done:     make(chan struct{}),
		tempDir:  tempDir,
		stopped:  make(chan struct{}),
		exitedCh: make(chan struct{}),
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

	if spec.Credentials.Username != "" || spec.Credentials.Password != "" || spec.Credentials.Response != "" {
		credsPath := filepath.Join(tempDir, "credentials")
		if err := writePrivate(credsPath, credentialsFile(spec.Credentials, spec.StaticChallenge)); err != nil {
			s.cleanup()
			return nil, err
		}
		args = append(args, "--credentials", credsPath)
	}
	if spec.Credentials.PrivateKeyPassword != "" {
		keyPassPath := filepath.Join(tempDir, "key.pass")
		if err := writePrivate(keyPassPath, spec.Credentials.PrivateKeyPassword+"\n"); err != nil {
			s.cleanup()
			return nil, err
		}
		args = append(args, "--key-password-file", keyPassPath)
	}
	// The helper terminates OpenVPN when its stdin reaches EOF. Keeping the
	// write end open for the session lifetime lets Stop signal the helper even
	// when the management interface is dead and kill fails with EPERM (D38/D39).
	args = append(args, "--exit-on-stdin-eof")

	cmd, err := spec.Helper.Command(args)
	if err != nil {
		s.cleanup()
		return nil, err
	}
	s.cmd = cmd

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		s.cleanup()
		return nil, err
	}
	s.stdinW = stdinW
	cmd.Stdin = stdinR

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		s.cleanup()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		s.cleanup()
		return nil, err
	}
	s.outR = stdout
	s.errR = stderr
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		s.cleanup()
		return nil, fmt.Errorf("could not start OpenVPN: %w", err)
	}
	// The child owns its copy of the read end.
	_ = stdinR.Close()

	var outWG sync.WaitGroup
	outWG.Add(2)
	go func() {
		defer outWG.Done()
		s.readProcessOutput(stdout)
	}()
	go func() {
		defer outWG.Done()
		s.readProcessOutput(stderr)
	}()

	mgmtCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	mgmt, err := DialManagement(mgmtCtx, mgmtAddr, password, 20*time.Second)
	cancel()
	if err != nil {
		// D40: stop and reap the child and wait for the pipe readers so a
		// failed start does not leak zombies, goroutines or session files.
		s.stopOnce.Do(func() { close(s.stopped) })
		s.closeStdin()
		killProcessFn(cmd)
		go s.waitLocal(cmd, &outWG)
		select {
		case <-s.done:
		case <-time.After(5 * time.Second):
		}
		if detail := s.recentOutput(); detail != "" {
			return nil, fmt.Errorf("%w\nOpenVPN output:\n%s", err, detail)
		}
		return nil, err
	}

	// Start the management reader before exposing the client so the lifecycle
	// goroutine can wait for it before closing the events channel (D2).
	if !s.attachMgmt(mgmt) {
		mgmt.Close()
		select {
		case <-s.done:
		case <-time.After(5 * time.Second):
		}
		return nil, errors.New("OpenVPN exited during startup")
	}
	go func() {
		defer s.mgmtWG.Done()
		s.readManagement(mgmt)
	}()

	go s.waitLocal(cmd, &outWG)
	s.startNetworkWatcher()
	return s, nil
}

// waitLocal reaps the local helper/OpenVPN process and closes the session once
// all output and management readers have finished.
func (s *Session) waitLocal(cmd *exec.Cmd, outWG *sync.WaitGroup) {
	// The pipes must be drained before Wait is called, otherwise the last
	// lines (for example AUTH_FAILED) are lost (D41).
	outWG.Wait()
	waitErr := cmd.Wait()
	s.markExited()
	mgmt := s.currentMgmt()
	if mgmt != nil {
		mgmt.Close()
	}
	s.mgmtWG.Wait()
	s.closeStdin()
	s.cleanup()
	errText := ""
	if waitErr != nil {
		errText = waitErr.Error()
	}
	if s.isStopped() {
		errText = ""
	}
	s.finish.Do(func() {
		s.emit(Event{Kind: EventExited, Error: errText})
		s.closeEvents()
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
		s.stopWatch.Do(func() {
			go func() {
				select {
				case <-s.done:
					return
				case <-time.After(serviceStopWait):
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
	s.stopWatch.Do(func() {
		go s.stopLocal(cmd)
	})
}

func (s *Session) stopLocal(cmd *exec.Cmd) {
	if s.waitExited(stopGracePeriod) {
		return
	}
	killProcessFn(cmd)
	if s.waitExited(killWaitPeriod) {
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
	if s.outR != nil {
		_ = s.outR.Close()
	}
	if s.errR != nil {
		_ = s.errR.Close()
	}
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
			s.connected = state == model.StateConnected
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
	pass := c.Password
	if staticChallenge && c.Response != "" {
		// OpenVPN's SCRV1 format: SCRV1:<base64(password)>:<base64(response)>.
		pass = "SCRV1:" + base64.StdEncoding.EncodeToString([]byte(c.Password)) +
			":" + base64.StdEncoding.EncodeToString([]byte(c.Response))
	}
	return c.Username + "\n" + pass + "\n"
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
		overwriteTree(p)
		if err := os.RemoveAll(p); err != nil {
			return err
		}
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
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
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
		if s.tempDir == "" {
			return
		}
		// Best-effort overwrite of the credential files before unlinking them.
		for _, name := range []string{"credentials", "key.pass", "management.pass"} {
			p := filepath.Join(s.tempDir, name)
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				if f, err := os.OpenFile(p, os.O_WRONLY, 0o600); err == nil {
					zeros := make([]byte, st.Size())
					_, _ = f.Write(zeros)
					_ = f.Sync()
					f.Close()
				}
			}
		}
		_ = os.RemoveAll(s.tempDir)
	})
}
