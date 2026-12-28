// Package helper implements the privileged side of the desktop client. It is
// built as a separate binary and is meant to be root-owned (setuid, pkexec or
// passwordless sudo). The GUI passes it only a profile path, credential paths,
// a management endpoint and policy flags; the helper re-sanitizes the profile,
// removes every dangerous directive, and builds the OpenVPN argv itself so a
// tampered config cannot run a script as root.
package helper

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/dnspolicy"
	"github.com/smhasnanmonir/openvpn/desktop/internal/profile"
)

var StateDir = stateDir()

// Main dispatches a helper subcommand and returns a process exit code.
func Main(args []string, env []string) int {
	// Under a setuid install the real uid is the caller and the environment is
	// fully attacker-controlled. Drop it before anything can read os.Getenv.
	if os.Getuid() > 0 && os.Geteuid() == 0 {
		os.Clearenv()
		env = nil
	}
	if len(args) == 0 {
		usage()
		return 2
	}
	envm := envMap(env)
	cmd := args[0]
	// Restrict commands only in setuid mode (real uid != 0, effective root).
	// sudo relies on the sudoers `run *` argv restriction and pkexec on polkit
	// auth_admin, so legitimate root/admin invocations of cleanup/install work.
	if os.Getuid() > 0 && cmd != "run" && cmd != "doctor" && cmd != "version" && cmd != "--version" {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper: this command is only available when run directly as root")
		return 2
	}
	if StateDir == "" && cmd != "version" && cmd != "--version" && cmd != "doctor" {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper: this platform is not supported")
		return 2
	}
	switch cmd {
	case "run":
		if len(args) == 2 && args[1] == "--cleanup" {
			// Safe final-cleanup path reachable through the restricted sudo
			// (`helper run *`) and pkexec rules: no config or code is run.
			if err := ensureStateDir(); err != nil {
				fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
				return 1
			}
			lock, err := acquireSessionLockForCleanup(invokingUID(envm))
			if err != nil {
				fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
				return 1
			}
			defer lock.Release()
			_ = RemoveKillSwitch()
			_ = restoreResolvBackup()
			restoreStaleDNS()
			cleanupStaleSplits()
			removeStaleSessions()
			return 0
		}
		return runCommand(args[1:], envm)
	case "dns-up":
		policyPath, err := parsePolicyFlag(args[1:])
		if err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop dns-up:", err)
			return 2
		}
		if err := DNSUp(envm, policyPath); err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop dns-up:", err)
			return 1
		}
		return 0
	case "dns-down":
		if err := DNSDown(envm); err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop dns-down:", err)
		}
		return 0
	case "kill-switch-up":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: kill-switch-up <server-ip>[,<server-ip>...]")
			return 2
		}
		var ips []string
		for _, s := range strings.Split(args[1], ",") {
			if s = strings.TrimSpace(s); s != "" {
				ips = append(ips, s)
			}
		}
		var allows []serverAllow
		for _, ip := range ips {
			allows = append(allows, serverAllow{IP: ip, Proto: "udp", Port: 1194})
		}
		if err := InstallKillSwitch(allows, false); err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop kill-switch-up:", err)
			return 1
		}
		return 0
	case "kill-switch-down", "cleanup":
		_ = RemoveKillSwitch()
		_ = restoreResolvBackup()
		restoreStaleDNS()
		cleanupStaleSplits()
		removeStaleSessions()
		return 0
	case "install", "install-service":
		return installCommand(args[1:], false)
	case "uninstall", "uninstall-service":
		return installCommand(args[1:], true)
	case "serve":
		return serveCommand(args[1:])
	case "version", "--version":
		return versionCommand()
	case "doctor":
		printDoctor()
		return 0
	default:
		usage()
		return 2
	}
}

// invokingUID returns the uid of the unprivileged caller that asked for a
// session. Under setuid Main clears the environment and getuid() is the only
// source; under sudo SUDO_UID is set by sudo and is authoritative; under
// pkexec PKEXEC_UID is set by pkexec. When SUDO_UID is present, PKEXEC_UID is
// ignored.
func invokingUID(env map[string]string) int {
	if raw := strings.TrimSpace(env["SUDO_UID"]); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
	} else if raw := strings.TrimSpace(env["PKEXEC_UID"]); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
	}
	if uid := os.Getuid(); uid > 0 {
		return uid
	}
	return 0
}

// shouldBecomeRealRoot reports whether the helper is running setuid root for
// a non-root caller. It must switch its real uid/gid to root before starting
// OpenVPN so the root re-executed dns-up/dns-down hooks are not treated as an
// unprivileged setuid invocation.
func shouldBecomeRealRoot(ruid, euid int) bool { return ruid > 0 && euid == 0 }

func usage() {
	fmt.Fprintln(os.Stderr, `usage: openvpn-desktop-helper <command>

commands:
  run [options]            sanitize a profile and run openvpn as root
  install-service          install the platform privileged helper (root/admin)
  uninstall-service        remove the platform privileged helper
  dns-up                   apply the DNS policy from OpenVPN's script environment
  dns-down                 restore DNS
  kill-switch-up <ips>     install the nftables kill switch
  kill-switch-down         remove the kill switch
  cleanup                  remove the kill switch, restore resolv.conf, prune stale sessions
  doctor                   print the helper's environment and trusted tools`)
}

func printDoctor() {
	fmt.Printf("openvpn-desktop helper\n")
	fmt.Printf("uid=%d euid=%d\n", os.Getuid(), os.Geteuid())
	fmt.Printf("state dir: %s\n", StateDir)
	if p, err := findOpenVPN(); err == nil {
		fmt.Printf("%-11s %s\n", "openvpn:", p)
	} else {
		fmt.Printf("%-11s (not found: %v)\n", "openvpn:", err)
	}
	for _, name := range []string{"nft", "resolvectl", "resolvconf", "ip", "networksetup"} {
		if p, err := findTrusted(name); err == nil {
			fmt.Printf("%-11s %s\n", name+":", p)
		} else {
			fmt.Printf("%-11s (not found)\n", name+":")
		}
	}
}

type runOptions struct {
	config      string
	credentials string
	keyPassword string
	mgmtAddr    string
	mgmtPass    string
	requireDNS  bool
	killSwitch  bool
	fullDNS     bool
	allowLAN    bool
	fallbackDNS string
	perAppMode  string
	perAppExec  []string
	verb        int
	exitOnEOF   bool
}

func parseRun(args []string) (runOptions, error) {
	opt := runOptions{verb: 3, fullDNS: true}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--exit-on-stdin-eof" {
			opt.exitOnEOF = true
			continue
		}
		var key, val string
		if strings.HasPrefix(arg, "--") {
			if eq := strings.IndexByte(arg, '='); eq >= 0 {
				key, val = arg[:eq], arg[eq+1:]
			} else {
				key = arg
				if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
					val = args[i+1]
					i++
				}
			}
		} else {
			return opt, fmt.Errorf("unexpected argument %q", arg)
		}
		switch key {
		case "--config":
			opt.config = val
		case "--credentials":
			opt.credentials = val
		case "--key-password-file":
			opt.keyPassword = val
		case "--management":
			opt.mgmtAddr = val
		case "--management-password-file":
			opt.mgmtPass = val
		case "--require-dns":
			opt.requireDNS = val == "1" || strings.EqualFold(val, "true")
		case "--kill-switch":
			opt.killSwitch = val == "1" || strings.EqualFold(val, "true")
		case "--full-dns":
			opt.fullDNS = val == "1" || strings.EqualFold(val, "true")
		case "--allow-lan":
			opt.allowLAN = val == "1" || strings.EqualFold(val, "true")
		case "--fallback-dns":
			opt.fallbackDNS = val
		case "--per-app-mode":
			opt.perAppMode = strings.ToLower(strings.TrimSpace(val))
		case "--per-app-exec":
			if strings.TrimSpace(val) == "" {
				return opt, errors.New("--per-app-exec needs an absolute executable path")
			}
			opt.perAppExec = append(opt.perAppExec, val)
		case "--verb":
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 || n > 11 {
				return opt, fmt.Errorf("invalid --verb %q", val)
			}
			opt.verb = n
		case "--exit-on-stdin-eof":
			opt.exitOnEOF = val == "" || val == "1" || strings.EqualFold(val, "true")
		default:
			return opt, fmt.Errorf("unknown option %q", key)
		}
	}
	if opt.config == "" {
		return opt, errors.New("--config is required")
	}
	if opt.mgmtAddr == "" || opt.mgmtPass == "" {
		return opt, errors.New("--management and --management-password-file are required")
	}
	host, port, err := net.SplitHostPort(opt.mgmtAddr)
	if err != nil {
		return opt, fmt.Errorf("invalid management address: %w", err)
	}
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return opt, errors.New("the management interface must bind to loopback")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return opt, errors.New("invalid management port")
	}
	for _, item := range strings.Split(opt.fallbackDNS, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, ok := dnspolicy.NormalizeServer(item); !ok {
			return opt, fmt.Errorf("invalid fallback DNS server %q", item)
		}
	}
	switch opt.perAppMode {
	case "", "off":
		opt.perAppMode = "off"
	case "include", "exclude":
	default:
		return opt, fmt.Errorf("unknown --per-app-mode %q (off, include or exclude)", opt.perAppMode)
	}
	if opt.perAppMode != "off" && len(opt.perAppExec) == 0 {
		return opt, errors.New("--per-app-mode needs at least one --per-app-exec")
	}
	for _, exe := range opt.perAppExec {
		if !filepath.IsAbs(exe) || strings.ContainsAny(exe, "\r\n\x00") {
			return opt, fmt.Errorf("--per-app-exec must be an absolute path: %q", exe)
		}
	}
	return opt, nil
}

func runCommand(args []string, env map[string]string) int {
	opt, err := parseRun(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
		return 2
	}
	if !isPrivileged() {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper: this command must run with administrator/root privileges")
		return 2
	}
	if err := ensureStateDir(); err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
		return 1
	}
	ownerUID := invokingUID(env)
	lock, err := acquireSessionLock(ownerUID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
		return 1
	}
	defer lock.Release()
	removeStaleSessions()
	// Only one session may run at a time, so any DNS state on disk is stale.
	restoreStaleDNS()

	raw, err := readBoundedRegular(opt.config, 4<<20, ownerUID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper: read config:", err)
		return 1
	}
	clean, removed := profile.SanitizeConfig(string(raw))
	if err := profile.ValidateNoExternalFiles(clean); err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
		return 1
	}
	clean = stripManagedSetenv(clean)
	clean = profile.WithServerCertificateUsage(clean)
	trust := profile.ValidateTrust(clean)
	if !trust.Allowed {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", trust.Message)
		return 1
	}
	if len(removed) > 0 {
		fmt.Fprintf(os.Stderr, "[openvpn-desktop] removed profile directives: %s\n", strings.Join(removed, ", "))
	}
	staticChallenge, hasAuthUserPass := staticChallengeConfig(clean)

	workDir, err := os.MkdirTemp(StateDir, "run-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
		return 1
	}
	_ = secureDir(workDir)
	defer os.RemoveAll(workDir)
	policyPath := filepath.Join(workDir, "policy.json")
	policy := dnsPolicy{
		Version:     1,
		RequireDNS:  opt.requireDNS,
		FallbackDNS: dnspolicy.ParseFallback(opt.fallbackDNS),
		FullDNS:     opt.fullDNS,
	}
	if err := writePolicyFile(policyPath, policy); err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
		return 1
	}

	var allows []serverAllow
	if opt.killSwitch {
		pinned, _, err := pinRemoteHosts(clean)
		if err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop helper: kill switch:", err)
			return 1
		}
		clean = pinned
		allows = serverAllowList(clean)
		if len(allows) == 0 {
			fmt.Fprintln(os.Stderr, "openvpn-desktop helper: kill switch: no server address could be resolved")
			return 1
		}
	}

	configPath := filepath.Join(workDir, "openvpn.conf")
	if err := writeFile(configPath, []byte(clean), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
		return 1
	}
	credsPath := ""
	if opt.credentials != "" && !staticChallenge {
		data, err := readBoundedRegular(opt.credentials, 64<<10, ownerUID)
		if err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop helper: credentials:", err)
			return 1
		}
		credsPath = filepath.Join(workDir, "credentials")
		if err := writeFile(credsPath, data, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
			return 1
		}
	}
	keyPassPath := ""
	if opt.keyPassword != "" {
		data, err := readBoundedRegular(opt.keyPassword, 64<<10, ownerUID)
		if err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop helper: key password:", err)
			return 1
		}
		keyPassPath = filepath.Join(workDir, "key.pass")
		if err := writeFile(keyPassPath, data, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
			return 1
		}
	}
	mgmtPassPath := filepath.Join(workDir, "management.pass")
	mgmtPass, err := readBoundedRegular(opt.mgmtPass, 4096, ownerUID)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper: management password:", err)
		return 1
	}
	if err := writeFile(mgmtPassPath, mgmtPass, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
		return 1
	}

	if shouldBecomeRealRoot(os.Getuid(), os.Geteuid()) {
		if err := becomeRealRoot(); err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop helper: cannot switch to real uid 0 for the DNS hooks:", err)
			return 1
		}
	}
	if opt.killSwitch && !supportsKillSwitch() {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper: the kill switch is implemented for Linux only")
		return 1
	}
	if opt.killSwitch {
		if err := InstallKillSwitch(allows, opt.perAppMode != "off"); err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop helper: could not install kill switch:", err)
			return 1
		}
		// The table stays across in-session retries; kill-switch-down/cleanup
		// removes it on the final disconnect.
	}

	openvpn, err := findOpenVPN()
	if err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
		return 1
	}
	self, err := os.Executable()
	if err != nil || self == "" {
		self = "openvpn-desktop-helper"
	}
	self = filepath.Clean(self)
	mgmtHost, mgmtPort, _ := net.SplitHostPort(opt.mgmtAddr)

	argsOpenVPN := []string{
		"--config", configPath,
		"--management", mgmtHost, mgmtPort, mgmtPassPath,
		"--auth-nocache",
		"--persist-key",
		"--verb", strconv.Itoa(opt.verb),
	}
	// OpenVPN 2.7 otherwise runs its own DNS script, which would bypass the
	// fail-closed policy. Windows uses --block-outside-dns instead.
	argsOpenVPN = append(argsOpenVPN, dnsUpdownArgs()...)
	argsOpenVPN = append(argsOpenVPN, platformRunArgs(self, policyPath)...)
	stopCtrl, stopArgs, err := prepareRunStop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", err)
		return 1
	}
	defer stopCtrl.Close()
	argsOpenVPN = append(argsOpenVPN, stopArgs...)
	if staticChallenge {
		// With --management-query-passwords OpenVPN asks the GUI management
		// connection for the username and SCRV1/concatenated password instead
		// of reading an auth file and wrapping a static-challenge response on
		// stdin. Never pass an auth file here: doing both wraps SCRV1 twice.
		argsOpenVPN = append(argsOpenVPN, "--management-query-passwords")
		if !hasAuthUserPass {
			argsOpenVPN = append(argsOpenVPN, "--auth-user-pass")
		}
	} else if credsPath != "" {
		argsOpenVPN = append(argsOpenVPN, "--auth-user-pass", credsPath)
	}
	if keyPassPath != "" {
		argsOpenVPN = append(argsOpenVPN, "--askpass", keyPassPath)
	}

	cmd := exec.Command(openvpn, argsOpenVPN...)
	// The lock fd is inherited by OpenVPN (Unix) so a SIGKILLed helper does
	// not release the session lock while OpenVPN keeps running.
	inheritSessionLock(cmd, lock)
	cmd.Dir = workDir
	cmd.Env = minimalEnv(opt)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if !opt.exitOnEOF {
		cmd.Stdin = os.Stdin
	}
	split, err := startSplit(splitSpec{
		Mode:        opt.perAppMode,
		Executables: opt.perAppExec,
		UID:         ownerUID,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper: per-app split tunneling:", err)
		return 1
	}
	if split != nil {
		defer split.Stop()
	}

	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper: start openvpn:", err)
		return 1
	}
	if split != nil {
		if setter, ok := split.(vpnProcessSetter); ok {
			if err := setter.SetVPNProcess(cmd.Process.Pid); err != nil {
				fmt.Fprintln(os.Stderr, "openvpn-desktop helper: per-app split VPN process:", err)
				_ = cmd.Process.Kill()
				_, _ = cmd.Process.Wait()
				return 1
			}
		}
	}

	waitCh := make(chan error, 1)
	waitDone := make(chan struct{})
	go func() {
		err := cmd.Wait()
		close(waitDone)
		waitCh <- err
	}()
	if opt.exitOnEOF {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			stopCtrl.Stop(cmd, opt.mgmtAddr, strings.TrimSpace(string(mgmtPass)), waitDone)
		}()
	}

	sigCh := make(chan os.Signal, 8)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigCh)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-sigCh:
				_ = cmd.Process.Signal(sig)
			case <-done:
				return
			}
		}
	}()

	waitErr := <-waitCh
	close(done)
	_ = restoreResolvBackup()
	refusalPath := filepath.Join(workDir, "dns-refused")
	if data, rerr := os.ReadFile(refusalPath); rerr == nil {
		reason := strings.TrimSpace(string(data))
		if reason == "" {
			reason = "the fail-closed DNS policy refused the connection"
		}
		fmt.Fprintf(os.Stderr, "openvpn-desktop helper: DNS policy refused: %s\n", reason)
		return exitDNSRefused
	}
	if waitErr != nil {
		if exit, ok := waitErr.(*exec.ExitError); ok {
			return exit.ExitCode()
		}
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper:", waitErr)
		return 1
	}
	return 0
}

func stripManagedSetenv(config string) string {
	lines := strings.Split(config, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		tokens, err := profile.TokenizeLine(line)
		if err == nil && len(tokens) >= 2 && (strings.EqualFold(tokens[0], "setenv") || strings.EqualFold(tokens[0], "setenv-safe")) {
			name := strings.ToUpper(tokens[1])
			if strings.HasPrefix(name, "OPENVPN_DESKTOP_") || strings.HasPrefix(name, "DESKTOP_") ||
				strings.HasPrefix(name, "SUDO_") || strings.HasPrefix(name, "PKEXEC_") ||
				strings.HasPrefix(name, "LD_") || name == "PATH" || name == "HOME" {
				continue
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// staticChallengeConfig reports whether the sanitized profile contains a
// static-challenge directive, and whether it also contains auth-user-pass.
func staticChallengeConfig(config string) (staticChallenge, hasAuthUserPass bool) {
	for _, line := range strings.Split(config, "\n") {
		tokens, err := profile.TokenizeLine(line)
		if err != nil || len(tokens) == 0 {
			continue
		}
		switch tokens[0] {
		case "static-challenge":
			staticChallenge = true
		case "auth-user-pass":
			hasAuthUserPass = true
		}
	}
	return staticChallenge, hasAuthUserPass
}

// pinRemoteHosts resolves every hostname in a remote directive to IP addresses
// and rewrites the config to use them. A kill switch blocks DNS, so OpenVPN
// must not need to resolve a hostname after the firewall is installed. It
// returns the list of IPs to allow through the firewall.
func pinRemoteHosts(config string) (string, []string, error) {
	lines := strings.Split(config, "\n")
	out := make([]string, 0, len(lines))
	seenIP := map[string]bool{}
	var ips []string
	for _, line := range lines {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 || !strings.EqualFold(fields[0], "remote") {
			out = append(out, line)
			continue
		}
		host := fields[1]
		if net.ParseIP(host) != nil {
			if !seenIP[host] {
				seenIP[host] = true
				ips = append(ips, host)
			}
			out = append(out, line)
			continue
		}
		addrs, err := net.LookupIP(host)
		if err != nil || len(addrs) == 0 {
			return "", nil, fmt.Errorf("could not resolve %q before installing the kill switch: %v", host, err)
		}
		for _, addr := range addrs {
			ip := addr.String()
			if addr.To4() != nil {
				ip = addr.To4().String()
			}
			if !seenIP[ip] {
				seenIP[ip] = true
				ips = append(ips, ip)
			}
			rest := ""
			if len(fields) > 2 {
				rest = " " + strings.Join(fields[2:], " ")
			}
			out = append(out, "remote "+ip+rest)
		}
	}
	if len(ips) == 0 {
		return "", nil, errors.New("no remote server address could be resolved")
	}
	return strings.Join(out, "\n"), ips, nil
}

func ensureStateDir() error {
	if StateDir == "" || !filepath.IsAbs(StateDir) {
		return errors.New("this platform has no privileged state directory")
	}
	if err := ensureSecureStateDir(StateDir); err != nil {
		return err
	}
	return nil
}

func removeStaleSessions() {
	entries, err := os.ReadDir(StateDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-6 * time.Hour)
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "run-") && !strings.HasPrefix(name, "tmp-") && !strings.HasPrefix(name, "svc-") {
			continue
		}
		info, err := e.Info()
		if err == nil && info.ModTime().Before(cutoff) {
			removeTreeOverwriting(filepath.Join(StateDir, name))
		}
	}
}

// removeTreeOverwriting overwrites regular files with zeroes before removing
// a stale session/temp tree, so leftover credentials or policy files do not
// survive on disk after a crash.
func removeTreeOverwriting(path string) {
	st, err := os.Lstat(path)
	if err != nil {
		return
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return
	}
	if st.IsDir() {
		entries, err := os.ReadDir(path)
		if err == nil {
			for _, e := range entries {
				removeTreeOverwriting(filepath.Join(path, e.Name()))
			}
		}
		_ = os.Remove(path)
		return
	}
	if st.Mode().IsRegular() && st.Size() > 0 {
		if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			buf := make([]byte, 64*1024)
			remaining := st.Size()
			for remaining > 0 {
				n := int64(len(buf))
				if remaining < n {
					n = remaining
				}
				if _, werr := f.Write(buf[:n]); werr != nil {
					break
				}
				remaining -= n
			}
			_ = f.Sync()
			_ = f.Close()
		}
	}
	_ = os.Remove(path)
}

const exitDNSRefused = 78

// readBoundedRegular opens path without following links, checks the opened
// file's owner and mode, and reads from that same descriptor. allowedUID is
// the invoking user's uid (0 for a direct root invocation); a file owned by
// root or that user is accepted.
func readBoundedRegular(path string, max int64, allowedUID int) ([]byte, error) {
	return openBoundedRegular(path, max, allowedUID)
}

type dnsPolicy struct {
	Version     int      `json:"version"`
	RequireDNS  bool     `json:"requireDns"`
	FallbackDNS []string `json:"fallbackDns,omitempty"`
	FullDNS     bool     `json:"fullDns"`
}

func writePolicyFile(path string, p dnsPolicy) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFile(path, data, 0o600)
}

func readPolicyFile(path string) (dnsPolicy, error) {
	var p dnsPolicy
	if path == "" {
		return p, errors.New("Require tunnel DNS policy file is missing: pass --policy <path>")
	}
	allowedUID := 0
	if uid := os.Getuid(); uid > 0 {
		allowedUID = uid // allows non-root unit tests; the real hook runs as uid 0
	}
	data, err := readBoundedRegular(path, 64<<10, allowedUID)
	if err != nil {
		return p, fmt.Errorf("read policy file: %w", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("parse policy file: %w", err)
	}
	if p.Version != 1 {
		return p, fmt.Errorf("unsupported policy file version %d", p.Version)
	}
	fallback := make([]string, 0, len(p.FallbackDNS))
	for _, item := range p.FallbackDNS {
		if strings.TrimSpace(item) == "" {
			continue
		}
		if _, ok := dnspolicy.NormalizeServer(item); !ok {
			return p, fmt.Errorf("invalid fallback DNS server %q in the policy file", item)
		}
		fallback = append(fallback, item)
	}
	p.FallbackDNS = fallback
	return p, nil
}

func parsePolicyFlag(args []string) (string, error) {
	path := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--policy" && i+1 < len(args) {
			path = args[i+1]
			i++
			continue
		}
		if strings.HasPrefix(args[i], "--policy=") {
			path = strings.TrimPrefix(args[i], "--policy=")
			continue
		}
		return "", fmt.Errorf("unknown dns-up argument %q", args[i])
	}
	if strings.TrimSpace(path) == "" {
		return "", errors.New("Require tunnel DNS policy file is missing: pass --policy <path>")
	}
	return path, nil
}

func writeFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i > 0 {
			m[kv[:i]] = kv[i+1:]
		}
	}
	return m
}

func boolFlag(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// Drain is used by tests to read a pipe fully.
func Drain(r io.Reader) string {
	b, _ := io.ReadAll(bufio.NewReader(r))
	return string(b)
}
