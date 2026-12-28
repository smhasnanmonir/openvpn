// Package app is the desktop client's business logic. It owns the vault, the
// active OpenVPN session, the bounded retry supervisor, the log ring buffer and
// the public-IP check. The MyGo view reads thread-safe snapshots and calls the
// methods here; it never touches OpenVPN directly.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/captiveportal"
	"github.com/smhasnanmonir/openvpn/desktop/internal/dnspolicy"
	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
	"github.com/smhasnanmonir/openvpn/desktop/internal/ovpn"
	"github.com/smhasnanmonir/openvpn/desktop/internal/profile"
	"github.com/smhasnanmonir/openvpn/desktop/internal/settings"
	"github.com/smhasnanmonir/openvpn/desktop/internal/vault"
)

const maxLogLines = 500

// Retry policy and close deadline are variables so tests can shorten them.
var (
	retryPolicy   = ovpn.DefaultRetryPolicy
	closeLoopWait = 16 * time.Second

	// Overridable in tests; production uses the real OS and helper.
	killSwitchSupported = func() bool { return runtime.GOOS == "linux" }
	cleanupKillSwitchFn = ovpn.CleanupKillSwitch
)

const (
	authFailedMessage = "Authentication failed. Check the username, password and any static-challenge response."
	dnsPolicyMessage  = "The connection was stopped by the fail-closed DNS policy. Add a fallback DNS server in Settings or use a profile that pushes a resolver."
	certVerifyMessage = "The server certificate could not be verified. The connection was stopped."
)

// Notifier receives user-visible events. main wires it to a desktop
// notification (and a no-op fallback when notifications are unavailable).
type Notifier interface {
	Notify(title, body string)
}

type nopNotifier struct{}

func (nopNotifier) Notify(string, string) {}

// Service is safe for concurrent use.
type Service struct {
	mu       sync.RWMutex
	ctlMu    sync.Mutex
	vault    *vault.Vault
	dataDir  string
	helper   ovpn.HelperInfo
	notifier Notifier

	snap     model.Snapshot
	logs     []model.LogEntry
	publicIP model.PublicIPState
	portal   model.PortalState

	session       *ovpn.Session
	desired       bool
	ctx           context.Context
	cancel        context.CancelFunc
	closed        bool
	portalChecked bool
	gen           uint64
	loopDone      chan struct{}
}

// New creates a service for an unlocked vault.
func New(v *vault.Vault, dataDir string, helper ovpn.HelperInfo, notifier Notifier) *Service {
	if notifier == nil {
		notifier = nopNotifier{}
	}
	// Remove plaintext credential files left behind by a previous crash (D43).
	_ = ovpn.SweepSessions(dataDir)
	s := &Service{
		vault:    v,
		dataDir:  dataDir,
		helper:   helper,
		notifier: notifier,
		snap:     model.Snapshot{State: model.StateDisconnected},
	}
	if id := v.Selected(); id != "" {
		if p, ok := v.Profile(id); ok {
			s.snap.ProfileID = id
			s.snap.ProfileName = p.Summary.Name
			s.snap.ProfileEmoji = p.Summary.Emoji
			s.snap.Details.ServerHost = p.Summary.Metadata.ServerHost
			s.snap.Details.ServerPort = p.Summary.Metadata.ServerPort
			s.snap.Details.Protocol = p.Summary.Metadata.ProtocolLabel()
		}
	}
	// Recover a kill-switch table left installed by a crash. The helper keeps
	// the table until `run --cleanup` on the final stop. Startup recovery runs
	// through s.loopDone so an auto-connect/Connect waits for it instead of
	// racing the cleanup.
	if killSwitchSupported() && s.helper.Available && s.helper.Mode != ovpn.PrivilegeService &&
		v.Settings().KillSwitch {
		recoveryDone := make(chan struct{})
		s.loopDone = recoveryDone
		go func() {
			defer close(recoveryDone)
			s.recoverKillSwitch(s.Helper())
		}()
	}
	return s
}

func (s *Service) recoverKillSwitch(h ovpn.HelperInfo) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := cleanupKillSwitchFn(ctx, h); err != nil && !strings.Contains(strings.ToLower(err.Error()), "canceled") {
		s.addLog(model.LogWarn, "Kill-switch startup cleanup: "+err.Error())
	}
}

// helperRecoveryPath is the full installed helper path shown in recovery
// commands. The restricted sudoers rule and the package layouts use the full
// path, not a bare command name.
func helperRecoveryPath(h ovpn.HelperInfo) string {
	if p := strings.TrimSpace(h.Path); p != "" {
		return p
	}
	return "/usr/local/libexec/openvpn-desktop/openvpn-desktop-helper"
}

func killSwitchActiveMessage(h ovpn.HelperInfo) string {
	return "Kill switch is still active; networking is blocked. Run " + helperRecoveryPath(h) + " run --cleanup or reconnect"
}

// cleanupKillSwitch removes the Linux nftables kill switch after the final
// stop of a session (Disconnect, fatal failure, retries exhausted, Close or
// Lock). On other platforms it is a no-op.
func (s *Service) cleanupKillSwitch(cfg settings.Settings) {
	if !killSwitchSupported() || !cfg.KillSwitch {
		return
	}
	h := s.Helper()
	if h.Mode == ovpn.PrivilegeService || !h.Available {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := cleanupKillSwitchFn(ctx, h); err != nil {
		msg := killSwitchActiveMessage(h)
		s.addLog(model.LogWarn, "Kill-switch cleanup: "+err.Error()+": "+msg)
		s.mu.Lock()
		if cur := strings.TrimSpace(s.snap.Error); cur == "" {
			s.snap.Error = msg
		} else if !strings.Contains(cur, msg) {
			s.snap.Error = cur + " " + msg
		}
		s.mu.Unlock()
		s.notifier.Notify("OpenVPN Desktop", msg)
		return
	}
	s.mu.Lock()
	if strings.Contains(s.snap.Error, killSwitchActiveMessage(h)) {
		s.snap.Error = strings.TrimSpace(strings.ReplaceAll(s.snap.Error, killSwitchActiveMessage(h), ""))
	}
	s.mu.Unlock()
}

// Vault exposes the vault for the settings/profile screens.
func (s *Service) Vault() *vault.Vault { return s.vault }

// Helper returns how the privileged helper will be launched.
func (s *Service) Helper() ovpn.HelperInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.helper
}

// SetHelper updates the helper discovery after a successful install.
func (s *Service) SetHelper(h ovpn.HelperInfo) {
	s.mu.Lock()
	s.helper = h
	s.mu.Unlock()
}

// Snapshot returns a copy of the current UI state.
func (s *Service) Snapshot() model.Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := s.snap
	snap.Stats = s.snap.Stats
	return snap
}

// Logs returns a copy of the log ring buffer, oldest first.
func (s *Service) Logs() []model.LogEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]model.LogEntry, len(s.logs))
	copy(out, s.logs)
	return out
}

// Portal returns the last captive-portal probe.
func (s *Service) Portal() model.PortalState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.portal
}

// CheckPortal probes the configured connectivity URL and classifies the
// result. It runs in the background; the UI polls Portal().
func (s *Service) CheckPortal() {
	url := s.vault.Settings().PortalProbeURL
	s.mu.Lock()
	s.portal = model.PortalState{Status: model.PortalChecking, ProbeURL: url}
	s.mu.Unlock()
	go func() {
		res := captiveportal.Probe(context.Background(), nil, url)
		state := portalState(res, url)
		s.mu.Lock()
		s.portal = state
		s.mu.Unlock()
		switch state.Status {
		case model.PortalDetected:
			s.addLog(model.LogWarn, "A captive portal was detected. Sign in on the network, then reconnect the VPN.")
		case model.PortalOffline:
			s.addLog(model.LogWarn, "Network check failed: "+state.Error)
		case model.PortalInternet:
			s.addLog(model.LogInfo, "Network check: internet is reachable.")
		}
	}()
}

func portalState(res captiveportal.Result, probeURL string) model.PortalState {
	state := model.PortalState{URL: res.PortalURL, Error: res.Err, ProbeURL: probeURL, CheckedAt: time.Now()}
	switch res.Status {
	case captiveportal.StatusInternet:
		state.Status = model.PortalInternet
	case captiveportal.StatusPortal:
		state.Status = model.PortalDetected
	default:
		state.Status = model.PortalOffline
	}
	return state
}

// PauseForPortal stops the tunnel so the user can sign in on the underlying
// network. The UI must not render the session as protected while this is set.
func (s *Service) PauseForPortal() error {
	snap := s.Snapshot()
	if !snap.State.IsActive() && snap.State != model.StateAuthFailed && snap.State != model.StateError {
		return errors.New("there is no active VPN session to pause")
	}
	s.Disconnect()
	s.mu.Lock()
	s.snap.PausedForPortal = true
	s.snap.ConnectedAt = time.Time{}
	s.mu.Unlock()
	s.addLog(model.LogWarn, "VPN paused for captive-portal sign-in. Traffic is not protected.")
	return nil
}

// ResumeFromPortal checks the network and reconnects if the portal has been
// completed. It runs in the background.
func (s *Service) ResumeFromPortal() error {
	snap := s.Snapshot()
	if snap.ProfileID == "" {
		return errors.New("select a profile first")
	}
	id := snap.ProfileID
	creds := s.vault.Credentials(id)
	url := s.vault.Settings().PortalProbeURL
	s.mu.Lock()
	s.portal = model.PortalState{Status: model.PortalChecking, ProbeURL: url}
	s.mu.Unlock()
	go func() {
		res := captiveportal.Probe(context.Background(), nil, url)
		state := portalState(res, url)
		s.mu.Lock()
		s.portal = state
		s.mu.Unlock()
		if state.Status != model.PortalInternet {
			s.addLog(model.LogWarn, "The network still looks like a captive portal. Finish signing in, then reconnect.")
			return
		}
		s.mu.Lock()
		s.snap.PausedForPortal = false
		s.mu.Unlock()
		if err := s.Connect(id, creds); err != nil {
			s.addLog(model.LogError, "Could not reconnect after the portal: "+err.Error())
		}
	}()
	return nil
}

func (s *Service) maybeCheckPortal() {
	if !s.vault.Settings().AutoPortalDetect {
		return
	}
	s.mu.Lock()
	if s.portalChecked {
		s.mu.Unlock()
		return
	}
	s.portalChecked = true
	s.mu.Unlock()
	s.CheckPortal()
}

// ClearLogs empties the in-memory log buffer. It does not touch any file,
// because the client never writes logs to disk.
func (s *Service) ClearLogs() {
	s.mu.Lock()
	s.logs = nil
	s.mu.Unlock()
}

// PublicIP returns the last public-IP check state.
func (s *Service) PublicIP() model.PublicIPState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.publicIP
}

// Settings returns the persisted settings.
func (s *Service) Settings() settings.Settings { return s.vault.Settings() }

// UpdateSettings applies a settings mutation and validates it.
func (s *Service) UpdateSettings(fn func(*settings.Settings) error) error {
	if err := s.vault.UpdateSettings(fn); err != nil {
		return err
	}
	s.addLog(model.LogInfo, "Settings saved.")
	return nil
}

// Profiles lists stored profiles.
func (s *Service) Profiles() []model.ProfileSummary {
	p, _ := s.vault.Profiles()
	return p
}

// Profile returns a stored profile.
func (s *Service) Profile(id string) (model.StoredProfile, bool) {
	return s.vault.Profile(id)
}

// Credentials returns the stored credentials for a profile.
func (s *Service) Credentials(id string) model.Credentials {
	return s.vault.Credentials(id)
}

// SetCredentials stores credentials (never the static-challenge response).
func (s *Service) SetCredentials(id string, c model.Credentials) error {
	c.Response = ""
	if err := s.vault.SetCredentials(id, c); err != nil {
		return err
	}
	s.addLog(model.LogInfo, "Credentials saved for the selected profile.")
	return nil
}

// SelectProfile persists the selected profile.
func (s *Service) SelectProfile(id string) error {
	if err := s.vault.Select(id); err != nil {
		return err
	}
	p, ok := s.vault.Profile(id)
	if !ok {
		return errors.New("profile not found")
	}
	s.mu.Lock()
	s.snap.ProfileID = id
	s.snap.ProfileName = p.Summary.Name
	s.snap.ProfileEmoji = p.Summary.Emoji
	s.snap.Details.ServerHost = p.Summary.Metadata.ServerHost
	s.snap.Details.ServerPort = p.Summary.Metadata.ServerPort
	s.snap.Details.Protocol = p.Summary.Metadata.ProtocolLabel()
	s.mu.Unlock()
	s.addLog(model.LogInfo, "Selected profile: "+p.Summary.Name)
	return nil
}

// DeleteProfile removes a profile and its credentials.
func (s *Service) DeleteProfile(id string) error {
	if err := s.vault.DeleteProfile(id); err != nil {
		return err
	}
	s.mu.Lock()
	if s.snap.ProfileID == id {
		s.snap.ProfileID = ""
		s.snap.ProfileName = ""
		s.snap.ProfileEmoji = ""
		s.snap.Details = model.ConnectionDetails{}
	}
	s.mu.Unlock()
	s.addLog(model.LogInfo, "Profile deleted.")
	return nil
}

// Connect builds the hardened configuration and starts the session. It returns
// a policy error synchronously (wrong trust anchor, AEAD-only mismatch, missing
// credentials) so the UI can explain it without a retry loop.
func (s *Service) Connect(profileID string, creds model.Credentials) error {
	stored, ok := s.vault.Profile(profileID)
	if !ok {
		return errors.New("select a profile first")
	}
	// D71: snapshot the settings once per Connect so retries use one policy.
	cfg := s.vault.Settings()
	if err := cfg.Validate(); err != nil {
		return err
	}
	if cfg.PerAppMode != settings.PerAppOff && runtime.GOOS != "linux" {
		return errors.New("per-app split tunneling is implemented for Linux only")
	}
	if cfg.KillSwitch && !killSwitchSupported() {
		return errors.New("the nftables kill switch is implemented for Linux only")
	}
	if stored.Summary.Metadata.NeedsPassword && creds.Username == "" {
		return errors.New("this profile needs a username and password; enter them on the Profiles tab")
	}
	if stored.Summary.Metadata.StaticChallenge != "" && creds.Response == "" {
		return errors.New("this profile uses a static challenge; enter the response before connecting")
	}
	fallback := dnspolicy.ParseFallback(cfg.FallbackDNS)
	runtimeConfig, err := profile.BuildRuntimeConfig(stored.Config, profile.BuildOptions{
		Settings:    cfg,
		FallbackDNS: fallback,
	})
	if err != nil {
		return err
	}

	s.ctlMu.Lock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.ctlMu.Unlock()
		return errors.New("the application is closing")
	}
	if s.desired {
		s.mu.Unlock()
		s.ctlMu.Unlock()
		return errors.New("a connection is already active")
	}
	prevDone := s.loopDone
	ctx, cancel := context.WithCancel(context.Background())
	s.gen++
	gen := s.gen
	done := make(chan struct{})
	s.loopDone = done
	s.desired = true
	s.portalChecked = false
	s.ctx = ctx
	s.cancel = cancel
	s.snap.State = model.StatePreparing
	s.snap.Error = ""
	s.snap.PausedForPortal = false
	s.snap.ProfileID = profileID
	s.snap.ProfileName = stored.Summary.Name
	s.snap.ProfileEmoji = stored.Summary.Emoji
	s.snap.ConnectedAt = time.Time{}
	s.snap.Stats = model.TrafficStats{}
	s.snap.DNSFallbackUsed = false
	s.snap.KillSwitch = cfg.KillSwitch
	s.snap.Details.ServerHost = stored.Summary.Metadata.ServerHost
	s.snap.Details.ServerPort = stored.Summary.Metadata.ServerPort
	s.snap.Details.Protocol = stored.Summary.Metadata.ProtocolLabel()
	s.snap.Details.MTU = profile.EffectiveMTULabel(cfg)
	s.mu.Unlock()
	s.ctlMu.Unlock()

	s.addLog(model.LogInfo, fmt.Sprintf("Connecting to %s using %s.", stored.Summary.Metadata.DisplayServer(), stored.Summary.Name))
	go func() {
		defer close(done)
		// P5: wait for the previous run loop off the UI thread, then re-check
		// cancellation before starting any process.
		if prevDone != nil {
			select {
			case <-prevDone:
			case <-ctx.Done():
				s.setStateIfCurrent(gen, model.StateDisconnected, "")
				return
			}
		}
		if ctx.Err() != nil || !s.isDesiredGen(gen) {
			s.setStateIfCurrent(gen, model.StateDisconnected, "")
			return
		}
		s.runLoop(ctx, gen, stored, creds, runtimeConfig, fallback, cfg)
	}()
	return nil
}

func (s *Service) runLoop(ctx context.Context, gen uint64, stored model.StoredProfile, creds model.Credentials, runtimeConfig string, fallback []string, cfg settings.Settings) {
	// Every exit from this loop is a final stop (Disconnect, fatal error,
	// retries exhausted, or Close/Lock): remove the kill switch table if it
	// was enabled for this session. In-session retries keep it installed.
	defer s.cleanupKillSwitch(cfg)
	policy := retryPolicy()
	attempts := 0
	firstAttempt := true
	for {
		if ctx.Err() != nil || !s.isDesiredGen(gen) {
			s.setStateIfCurrent(gen, model.StateDisconnected, "")
			return
		}
		if !firstAttempt && stored.Summary.Metadata.StaticChallenge != "" {
			// D71: a static-challenge response is single-use; never replay it.
			s.failIfCurrent(gen, model.StateAuthFailed, "The static-challenge response was already used. Enter a new response before reconnecting.")
			return
		}
		launchCreds := creds
		if !firstAttempt {
			launchCreds.Response = ""
		}
		firstAttempt = false
		session, err := s.launch(ctx, gen, stored, launchCreds, runtimeConfig, fallback, cfg)
		if err != nil {
			if ctx.Err() != nil || !s.isDesiredGen(gen) {
				s.setStateIfCurrent(gen, model.StateDisconnected, "")
				return
			}
			s.addLog(model.LogError, err.Error())
			s.maybeCheckPortal()
			if fatalConnectError(err.Error()) {
				s.failIfCurrent(gen, model.StateError, err.Error())
				return
			}
			attempts++
			if policy.ShouldGiveUp(attempts) {
				s.failIfCurrent(gen, model.StateError, "Could not establish the VPN after several attempts. Traffic is not protected.")
				return
			}
			s.setStateIfCurrent(gen, model.StateReconnecting, err.Error())
			if !s.waitCtx(ctx, gen, policy.Delay(attempts, nil)) {
				s.setStateIfCurrent(gen, model.StateDisconnected, "")
				return
			}
			continue
		}
		// D16/P3: a Disconnect between DialManagement and setSession must stop
		// the freshly started session and wait for it to exit before returning
		// so a new Connect cannot overlap its OpenVPN process.
		if ctx.Err() != nil || !s.isDesiredGen(gen) {
			s.stopSessionAndWait(session)
			s.setStateIfCurrent(gen, model.StateDisconnected, "")
			return
		}
		if !s.setSessionIfCurrent(gen, session) {
			s.stopSessionAndWait(session)
			s.setStateIfCurrent(gen, model.StateDisconnected, "")
			return
		}
		if ctx.Err() != nil || !s.isDesiredGen(gen) {
			s.setSessionIfCurrent(gen, nil)
			s.stopSessionAndWait(session)
			s.setStateIfCurrent(gen, model.StateDisconnected, "")
			return
		}
		exitErr, fatal, connected := s.consume(ctx, gen, session)
		stopped := s.stopSessionAndWait(session)
		s.setSessionIfCurrent(gen, nil)
		if !stopped {
			s.setStateIfCurrent(gen, model.StateError, ovpn.ErrStopTimeout.Error()+": OpenVPN did not exit after disconnect.")
			// The deferred final cleanup runs now, but the helper refuses
			// while the live session still holds the lock. Run it again once
			// the session is actually gone.
			go func() {
				<-session.Done()
				s.cleanupKillSwitch(cfg)
			}()
			return
		}
		if connected {
			attempts = 0
		}
		if !s.isDesiredGen(gen) || ctx.Err() != nil {
			if isStopFailure(exitErr) {
				s.setStateIfCurrent(gen, model.StateError, exitErr)
			} else {
				s.setStateIfCurrent(gen, model.StateDisconnected, "")
			}
			return
		}
		if fatal {
			state := model.StateError
			if isAuthFailure(exitErr) {
				state = model.StateAuthFailed
			}
			s.failIfCurrent(gen, state, exitErr)
			return
		}
		attempts++
		if policy.ShouldGiveUp(attempts) {
			s.failIfCurrent(gen, model.StateError, "The VPN connection was lost and could not be restored after several attempts. Traffic is not protected.")
			return
		}
		s.maybeCheckPortal()
		msg := "Connection lost; retrying."
		if exitErr != "" {
			msg = "Connection lost; retrying: " + exitErr
		}
		s.setStateIfCurrent(gen, model.StateReconnecting, msg)
		if !s.waitCtx(ctx, gen, policy.Delay(attempts, nil)) {
			s.setStateIfCurrent(gen, model.StateDisconnected, "")
			return
		}
	}
}

func (s *Service) launch(ctx context.Context, gen uint64, stored model.StoredProfile, creds model.Credentials, runtimeConfig string, fallback []string, cfg settings.Settings) (*ovpn.Session, error) {
	s.setStateIfCurrent(gen, model.StateConnecting, "")
	spec := ovpn.Spec{
		Helper:            s.Helper(),
		Config:            runtimeConfig,
		Credentials:       creds,
		Settings:          cfg,
		FallbackDNS:       fallback,
		DataDir:           s.dataDir,
		StaticChallenge:   stored.Summary.Metadata.StaticChallenge != "",
		PerAppMode:        string(cfg.PerAppMode),
		PerAppExecutables: append([]string(nil), cfg.PerAppExecutables...),
	}
	return ovpn.Start(ctx, spec)
}

func (s *Service) consume(ctx context.Context, gen uint64, session *ovpn.Session) (string, bool, bool) {
	lastErr := ""
	fatal := false
	stopRequested := false
	wasConnected := false
	events := session.Events()
	ctxDone := ctx.Done()
	for {
		var ev ovpn.Event
		var ok bool
		select {
		case ev, ok = <-events:
			if !ok {
				goto finished
			}
		case <-ctxDone:
			ctxDone = nil
			session.Stop()
			continue
		}
		switch ev.Kind {
		case ovpn.EventState:
			if ctx.Err() != nil || !s.isDesiredGen(gen) {
				continue
			}
			switch ev.State {
			case model.StateConnected:
				if fatal || stopRequested {
					// A fatal error already stopped this session; ignore a
					// late CONNECTED event instead of clearing the fatal flag.
					continue
				}
				s.mu.Lock()
				if s.gen != gen {
					s.mu.Unlock()
					continue
				}
				prev := s.snap.State
				s.snap.State = model.StateConnected
				s.snap.ConnectedAt = time.Now()
				s.snap.Error = ""
				s.mu.Unlock()
				wasConnected = true
				// D15: a fresh CONNECTED state resets the fatal flags.
				fatal = false
				lastErr = ""
				if prev != model.StateConnected {
					s.addLog(model.LogInfo, "Tunnel is up; traffic is protected.")
					s.notifier.Notify("OpenVPN Desktop", "Connected — traffic is protected.")
					if s.vault.Settings().AutoCheckIP {
						go s.CheckPublicIP()
					}
				}
			case model.StateAuthFailed:
				fatal = true
				lastErr = authFailedMessage
				if msg := strings.TrimSpace(ev.Error); msg != "" && msg != "authentication failed" {
					lastErr = msg
				}
				s.setStateIfCurrent(gen, model.StateAuthFailed, lastErr)
				session.Stop()
			default:
				s.setStateIfCurrent(gen, ev.State, ev.Error)
			}
		case ovpn.EventLog:
			s.addLog(ev.Log.Level, ev.Log.Message)
			if ctx.Err() != nil || !s.isDesiredGen(gen) {
				continue
			}
			if reason, isFatal := fatalLogReason(ev.Log.Message); isFatal {
				fatal = true
				lastErr = reason
				// Stop OpenVPN so it does not keep retrying internally, which
				// matches the "connection was stopped" message (P7).
				if !stopRequested {
					stopRequested = true
					session.Stop()
				}
			}
		case ovpn.EventStats:
			s.mu.Lock()
			if s.gen == gen {
				s.snap.Stats = ev.Stats
			}
			s.mu.Unlock()
		case ovpn.EventDetails:
			s.mu.Lock()
			if s.gen == gen {
				if ev.Details.ServerIP != "" {
					s.snap.Details.ServerIP = ev.Details.ServerIP
				}
				if ev.Details.ServerPort != "" {
					s.snap.Details.ServerPort = ev.Details.ServerPort
				}
				if ev.Details.VPNIP4 != "" {
					s.snap.Details.VPNIP4 = ev.Details.VPNIP4
				}
				if ev.Details.VPNIP6 != "" {
					s.snap.Details.VPNIP6 = ev.Details.VPNIP6
				}
				if ev.Details.TunName != "" {
					s.snap.Details.TunName = ev.Details.TunName
				}
				if ev.Details.DNSServers != "" {
					s.snap.Details.DNSServers = ev.Details.DNSServers
					s.snap.DNSFallbackUsed = ev.Details.DNSFallback
				}
			}
			s.mu.Unlock()
		case ovpn.EventExited:
			if ev.Error != "" {
				lastErr = ev.Error
			}
		}
	}
finished:
	if wasConnected {
		s.notifier.Notify("OpenVPN Desktop", "Disconnected.")
	}
	return lastErr, fatal, wasConnected
}

func (s *Service) isDesiredGen(gen uint64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.desired && !s.closed && s.gen == gen
}

func (s *Service) waitCtx(ctx context.Context, gen uint64, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return s.isDesiredGen(gen)
	}
}

// Disconnect stops the session and keeps the app running.
func (s *Service) Disconnect() {
	s.mu.Lock()
	s.snap.PausedForPortal = false
	if !s.desired && s.session == nil {
		s.mu.Unlock()
		return
	}
	s.desired = false
	cancel := s.cancel
	s.cancel = nil
	session := s.session
	gen := s.gen
	s.snap.State = model.StateDisconnecting
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.addLog(model.LogInfo, "Disconnecting…")
	if session != nil {
		session.Stop()
	} else {
		s.setStateIfCurrent(gen, model.StateDisconnected, "")
	}
}

// Reconnect stops the current session and starts a fresh one with the stored
// credentials. Connect waits for the previous run loop to finish (D16).
func (s *Service) Reconnect() error {
	snap := s.Snapshot()
	if snap.ProfileID == "" {
		return errors.New("no profile selected")
	}
	id := snap.ProfileID
	creds := s.vault.Credentials(id)
	s.Disconnect()
	return s.Connect(id, creds)
}

// CheckPublicIP performs the optional public-IP check. It never runs
// automatically at startup; the settings screen and the home screen's button
// invoke it.
func (s *Service) CheckPublicIP() {
	url := s.vault.Settings().PublicIPURL
	if url == "" {
		url = settings.Default().PublicIPURL
	}
	snap := s.Snapshot()
	s.mu.Lock()
	s.publicIP = model.PublicIPState{Loading: true, ThroughTunnel: snap.State == model.StateConnected}
	s.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			s.finishPublicIP("", err)
			return
		}
		req.Header.Set("User-Agent", "OpenVPN-Desktop/1.0")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			s.finishPublicIP("", err)
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 256))
		if err != nil {
			s.finishPublicIP("", err)
			return
		}
		if resp.StatusCode != http.StatusOK {
			s.finishPublicIP("", fmt.Errorf("public-IP service returned HTTP %d", resp.StatusCode))
			return
		}
		text := strings.TrimSpace(string(body))
		addr, err := netip.ParseAddr(text)
		if err != nil || !addr.IsValid() {
			s.finishPublicIP("", errors.New("the public-IP service returned an unexpected response"))
			return
		}
		s.finishPublicIP(addr.String(), nil)
	}()
}

func (s *Service) finishPublicIP(ip string, err error) {
	s.mu.Lock()
	state := model.PublicIPState{CheckedAt: time.Now(), ThroughTunnel: s.publicIP.ThroughTunnel}
	if err != nil {
		state.Error = err.Error()
	} else {
		state.IP = ip
	}
	s.publicIP = state
	s.mu.Unlock()
}

func (s *Service) addLog(level model.LogLevel, message string) {
	if message == "" {
		return
	}
	entry := model.LogEntry{Time: time.Now(), Level: level, Message: message}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logs = append(s.logs, entry)
	if len(s.logs) > maxLogLines {
		s.logs = s.logs[len(s.logs)-maxLogLines:]
	}
}

func (s *Service) setStateIfCurrent(gen uint64, state model.VPNState, errText string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen {
		return false
	}
	if errText != "" {
		s.snap.Error = errText
	}
	if state != "" {
		s.snap.State = state
	}
	if state == model.StateDisconnected {
		s.snap.ConnectedAt = time.Time{}
		s.snap.Error = ""
	}
	return true
}

func (s *Service) setSessionIfCurrent(gen uint64, session *ovpn.Session) bool {
	s.mu.Lock()
	if s.gen != gen {
		s.mu.Unlock()
		return false
	}
	s.session = session
	s.mu.Unlock()
	return true
}

// stopSessionAndWait stops s and waits (bounded by closeLoopWait) for it to
// fully exit before returning (P3).
func (s *Service) stopSessionAndWait(session *ovpn.Session) bool {
	if session == nil {
		return true
	}
	session.Stop()
	return waitClosed(session.Done(), time.Now().Add(closeLoopWait))
}

func (s *Service) failIfCurrent(gen uint64, state model.VPNState, message string) bool {
	s.mu.Lock()
	if s.gen != gen {
		s.mu.Unlock()
		return false
	}
	s.desired = false
	s.snap.State = state
	s.snap.Error = message
	s.snap.ConnectedAt = time.Time{}
	s.mu.Unlock()
	s.addLog(model.LogError, message)
	s.notifier.Notify("OpenVPN Desktop", "Connection failed: "+message)
	return true
}

// Close stops any session and locks the vault without clearing a remembered
// master password (used on application quit).
func (s *Service) Close() { s.close(false) }

// Lock stops any session and locks the vault, also clearing the remembered
// master password (used by the explicit Lock Vault action).
func (s *Service) Lock() { s.close(true) }

func (s *Service) close(forget bool) {
	s.ctlMu.Lock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.ctlMu.Unlock()
		return
	}
	s.closed = true
	s.desired = false
	cancel := s.cancel
	s.cancel = nil
	session := s.session
	done := s.loopDone
	s.mu.Unlock()
	s.ctlMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if session != nil {
		session.Stop()
	}
	deadline := time.Now().Add(closeLoopWait)
	if done != nil {
		waitClosed(done, deadline)
	}
	if session != nil {
		waitClosed(session.Done(), deadline)
	}
	if forget {
		s.vault.Lock()
	} else {
		s.vault.Wipe()
	}
}

func waitClosed(ch <-chan struct{}, deadline time.Time) bool {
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

func fatalLogReason(line string) (string, bool) {
	lower := strings.ToLower(line)
	if strings.Contains(lower, "auth_failed") {
		return authFailedMessage, true
	}
	if strings.Contains(lower, "require tunnel dns") ||
		strings.Contains(lower, "dns-up") ||
		strings.Contains(lower, "no usable tunnel dns") ||
		strings.Contains(lower, "dns requests cannot leak") ||
		strings.Contains(lower, "dns policy refused") ||
		strings.Contains(lower, "dns-refused") ||
		strings.Contains(lower, "fail-closed dns policy") {
		return dnsPolicyMessage, true
	}
	if certificateVerifyFailed(lower) {
		return certVerifyMessage, true
	}
	return "", false
}

var verifyErrorRE = regexp.MustCompile(`(?i)verify [a-z0-9 ]*error`)

// certificateVerifyFailed matches actual certificate verification failures.
// Generic TLS negotiation errors (server down, Wi-Fi drop) must stay
// retryable (D15/P7).
func certificateVerifyFailed(lower string) bool {
	if verifyErrorRE.MatchString(lower) {
		return true
	}
	if strings.Contains(lower, "certificate verify failed") {
		return true
	}
	if strings.Contains(lower, "peer-fingerprint") && strings.Contains(lower, "verification failed") {
		return true
	}
	if strings.Contains(lower, " is revoked") {
		return true
	}
	return false
}

func isAuthFailure(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "auth_failed") ||
		strings.Contains(lower, "authentication failed") ||
		strings.Contains(lower, "auth failed")
}

func isStopFailure(msg string) bool {
	return strings.HasPrefix(msg, ovpn.ErrStopTimeout.Error())
}

func fatalConnectError(msg string) bool {
	lower := strings.ToLower(msg)
	for _, marker := range []string{
		"no ca certificate", "no ca", "peer-fingerprint", "aead-only", "non-aead",
		"not installed", "privileged helper", "must run as root", "openvpn not found",
		"dns policy refused", "dns-refused", "dns requests cannot leak", "require tunnel dns",
		"no usable tunnel dns", "helper service is not running", "reinstall the helper",
		"update the privileged helper", "out of date",
		"protocol version mismatch", "unsupported helper service protocol",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// DataDir returns the directory used for sessions (also the vault's parent).
func (s *Service) DataDir() string { return s.dataDir }

// HelperHint explains how to enable the privileged helper.
func HelperHint(helper ovpn.HelperInfo) string {
	if helper.Mode == ovpn.PrivilegeService && helper.Available {
		return "Privileged helper service: " + helper.ServiceAddr
	}
	if helper.Available {
		return "Privileged helper: " + helper.Path + " (" + string(helper.Mode) + ")"
	}
	hint := "The privileged helper is not ready: " + helper.Detail
	if helper.InstallAvailable {
		switch runtime.GOOS {
		case "windows":
			return hint + "\nClick Install privileged helper below. Windows will ask for administrator approval; " +
				"install OpenVPN 2.7+ with the TAP-Windows6 driver first."
		case "darwin":
			return hint + "\nClick Install privileged helper below. macOS will ask for administrator approval; " +
				"install OpenVPN 2.7+ (Homebrew or official) first."
		default:
			return hint + "\nClick Install privileged helper below. polkit will ask for administrator approval."
		}
	}
	switch runtime.GOOS {
	case "windows":
		hint += "\nInstall the packaged helper, or run the Windows service installer from an elevated PowerShell. " +
			"Install OpenVPN 2.7+ with the TAP-Windows6 driver first."
	case "darwin":
		hint += "\nRun: sudo ./scripts/install-macos-service.sh. A root-owned OpenVPN 2.7+ binary is required."
	default:
		hint += "\nRun desktop/scripts/install-helper.sh once. Without it the app cannot create a TUN device."
	}
	return hint
}

// HelperSetupCommand is the platform command shown/copied in Settings.
func HelperSetupCommand(helper ovpn.HelperInfo) string {
	if helper.Available {
		return ""
	}
	switch runtime.GOOS {
	case "windows":
		return "powershell -ExecutionPolicy Bypass -File desktop\\scripts\\install-windows-service.ps1"
	case "darwin":
		return "sudo desktop/scripts/install-macos-service.sh"
	default:
		return "cd desktop && ./scripts/install-helper.sh"
	}
}

// Ensure data directory exists with private permissions.
func EnsureDataDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	// P1: only the app-created data directory gets the private DACL.
	_ = vault.ProtectDataDir(dir)
	return nil
}
